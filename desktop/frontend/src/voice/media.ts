// Browser WebRTC transport for a GPT-Live session: microphone and speech on
// media tracks, JSON events on the "oai-events" data channel. The SDP offer is
// exchanged for an answer by the backend; this module holds no credentials.

export type LiveMediaCallbacks = {
  exchange: (sdp: string) => Promise<string>;
  event: (event: Record<string, unknown>) => void;
  failed: (message: string) => void;
  level: (input: number, output: number) => void;
};

export const START_TIMEOUT_MS = 20_000;
export const LEVEL_INTERVAL_MS = 100;

export class LiveMedia {
  private readonly callbacks: LiveMediaCallbacks;
  private started = false;
  private done = false;
  private ready = false;
  private muted = false;
  private pending?: { resolve: () => void; reject: (error: Error) => void };
  private abort!: (error: Error) => void;
  private readonly aborted = new Promise<never>((_, reject) => { this.abort = reject; });
  private microphone?: MediaStream;
  private peer?: RTCPeerConnection;
  private channel?: RTCDataChannel;
  private audio?: HTMLAudioElement;
  private context?: AudioContext;
  private input?: AnalyserNode;
  private output?: AnalyserNode;
  private buffer = new Float32Array(512);
  private deadline?: ReturnType<typeof setTimeout>;
  private meter?: ReturnType<typeof setInterval>;

  constructor(callbacks: LiveMediaCallbacks, private options: { preview?: boolean } = {}) {
    this.callbacks = callbacks;
    this.aborted.catch(() => {});
  }

  // Resolves on session.started. Call it from a user gesture so that audio
  // playback and the audio context are allowed to start.
  start(): Promise<void> {
    if (this.started || this.done) return Promise.reject(new Error("Voice session already used"));
    this.started = true;
    const ready = new Promise<void>((resolve, reject) => { this.pending = { resolve, reject }; });
    if (window.isSecureContext === false) {
      this.fail("Voice requires HTTPS or localhost");
      return ready;
    }
    if ((!this.options.preview && !navigator.mediaDevices?.getUserMedia) || typeof RTCPeerConnection !== "function" || typeof AudioContext !== "function") {
      this.fail("Voice is not supported in this window");
      return ready;
    }
    this.context = new AudioContext();
    void this.context.resume().catch(() => {});
    this.audio = document.createElement("audio");
    this.audio.autoplay = true;
    this.connect().catch((error) => this.fail(error instanceof Error ? error.message : String(error)));
    return ready;
  }

  // Stop capture and playback immediately. Only signalling may outlive End.
  close(): void {
    if (this.done) return;
    const sent = this.send({ type: "session.close" });
    this.teardown(sent);
    this.pending?.reject(new DOMException("Voice session closed", "AbortError"));
  }

  mute(muted: boolean): void {
    this.muted = muted;
    this.microphone?.getAudioTracks().forEach((track) => { track.enabled = !muted; });
  }

  send(event: Record<string, unknown>): boolean {
    if (!this.ready || this.done || this.channel?.readyState !== "open") return false;
    try {
      this.channel.send(JSON.stringify(event));
      return true;
    } catch {
      // A closing or full channel must never prevent local mic teardown.
      return false;
    }
  }

  private async connect(): Promise<void> {
    if (!this.options.preview) {
      const request = navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      });
      request.then((stream) => { if (this.done) stopTracks(stream); }, () => {});
      try {
        this.microphone = await this.wait(request);
      } catch (error) {
        if (this.done) return;
        throw new Error(microphoneMessage(error));
      }
      this.mute(this.muted);
    }
    this.deadline = setTimeout(() => this.fail("Voice session did not start in time"), START_TIMEOUT_MS);

    const peer = new RTCPeerConnection();
    this.peer = peer;
    peer.ontrack = ({ track, streams }) => this.receive(track, streams[0] ?? new MediaStream([track]));
    peer.onconnectionstatechange = () => {
      if (peer.connectionState === "failed") this.fail("Voice connection failed");
    };
    if (this.microphone) {
      for (const track of this.microphone.getAudioTracks()) {
        track.onended = () => this.fail("Microphone disconnected");
        peer.addTrack(track, this.microphone);
      }
      this.input = this.analyser(this.microphone);
    } else {
      // Live needs incoming packets to start the greeting. An empty stream
      // or a recvonly transceiver connects but returns silence on WebKit.
      const audio = this.context!;
      const output = audio.createMediaStreamDestination();
      const source = audio.createOscillator();
      const gain = audio.createGain();
      gain.gain.value = 0;
      source.connect(gain);
      gain.connect(output);
      source.start();
      peer.addTrack(output.stream.getAudioTracks()[0], output.stream);
    }
    this.meter = setInterval(() => this.measure(), LEVEL_INTERVAL_MS);

    const channel = peer.createDataChannel("oai-events");
    this.channel = channel;
    channel.onmessage = ({ data }) => this.message(JSON.parse(data));
    channel.onclose = () => this.fail("Voice connection closed");

    await this.wait(peer.setLocalDescription(await this.wait(peer.createOffer())));
    if (peer.iceGatheringState !== "complete") {
      await this.wait(new Promise<void>((resolve) => {
        peer.addEventListener("icegatheringstatechange", () => {
          if (peer.iceGatheringState === "complete") resolve();
        });
      }));
    }
    const offer = peer.localDescription?.sdp;
    if (!offer) throw new Error("Missing local SDP offer");
    const answer = await this.wait(this.callbacks.exchange(offer));
    await this.wait(peer.setRemoteDescription({ type: "answer", sdp: answer }));
  }

  private message(event: Record<string, unknown>): void {
    if (this.done) return;
    if (event.type === "session.closed" && this.ready) {
      this.teardown();
      this.callbacks.event(event);
      return;
    }
    this.callbacks.event(event);
    if (this.done) return;
    if (event.type === "session.started" && !this.ready) {
      this.ready = true;
      clearTimeout(this.deadline);
      this.pending?.resolve();
    } else if (event.type === "session.closed") {
      this.fail("Voice session closed before it started");
    } else if (event.type === "error" && !this.ready) {
      const error = event.error as { message?: unknown } | undefined;
      this.fail(typeof error?.message === "string" ? error.message : "Voice session failed to start");
    }
  }

  private receive(track: MediaStreamTrack, stream: MediaStream): void {
    if (this.done || track.kind !== "audio" || !this.audio || !this.context) return;
    this.audio.srcObject = stream;
    this.play();
    this.output = this.analyser(stream);
  }

  private play(): void {
    this.audio?.play().catch(() => {
      if (this.done) return;
      document.addEventListener("pointerdown", this.unlock);
      document.addEventListener("keydown", this.unlock);
    });
  }

  private readonly unlock = (): void => {
    document.removeEventListener("pointerdown", this.unlock);
    document.removeEventListener("keydown", this.unlock);
    if (this.done) return;
    void this.context?.resume().catch(() => {});
    this.play();
  };

  // Analysers only observe; they are not connected to the destination, so the
  // audio element is the single playback path.
  private analyser(stream: MediaStream): AnalyserNode {
    const analyser = this.context!.createAnalyser();
    analyser.fftSize = this.buffer.length;
    this.context!.createMediaStreamSource(stream).connect(analyser);
    return analyser;
  }

  private measure(): void {
    const input = this.muted ? 0 : this.rms(this.input);
    this.callbacks.level(input, this.rms(this.output));
  }

  private rms(analyser: AnalyserNode | undefined): number {
    if (!analyser) return 0;
    analyser.getFloatTimeDomainData(this.buffer);
    let sum = 0;
    for (const sample of this.buffer) sum += sample * sample;
    return Math.min(1, Math.sqrt(sum / this.buffer.length) * 4);
  }

  private wait<T>(promise: Promise<T>): Promise<T> {
    return Promise.race([promise, this.aborted]);
  }

  private fail(message: string): void {
    if (this.done) return;
    this.teardown();
    this.pending?.reject(new Error(message));
    this.callbacks.failed(message);
  }

  private teardown(waitForClose = false): void {
    this.done = true;
    this.abort(new Error("Voice session closed"));
    clearTimeout(this.deadline);
    clearInterval(this.meter);
    document.removeEventListener("pointerdown", this.unlock);
    document.removeEventListener("keydown", this.unlock);
    if (this.microphone) stopTracks(this.microphone);
    const disconnect = () => {
      clearTimeout(this.deadline);
      this.channel?.close();
      this.peer?.close();
    };
    if (waitForClose && this.channel) {
      this.deadline = setTimeout(disconnect, 2000);
      this.channel.onmessage = ({ data }) => {
        if (JSON.parse(data).type === "session.closed") disconnect();
      };
    } else disconnect();
    if (this.audio) {
      this.audio.pause();
      this.audio.srcObject = null;
    }
    void this.context?.close().catch(() => {});
  }
}

function stopTracks(stream: MediaStream): void {
  stream.getTracks().forEach((track) => track.stop());
}

function microphoneMessage(error: unknown): string {
  const name = (error as { name?: unknown } | null)?.name;
  if (name === "NotAllowedError" || name === "SecurityError") return "Microphone access was denied";
  if (name === "NotFoundError" || name === "OverconstrainedError") return "No microphone is available";
  if (name === "NotReadableError") return "The microphone is in use by another application";
  return (error as { message?: string } | null)?.message ?? String(error);
}
