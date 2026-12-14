// LiveMedia: GPT-Live WebRTC transport with fake browser media APIs.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LEVEL_INTERVAL_MS, LiveMedia, START_TIMEOUT_MS, type LiveMediaCallbacks } from "../src/voice/media";

class FakeTrack {
  enabled = true;
  stopped = false;
  constructor(readonly kind = "audio") {}
  stop() { this.stopped = true; }
}

class FakeStream {
  constructor(readonly tracks: FakeTrack[] = [new FakeTrack()]) {}
  getTracks() { return this.tracks; }
  getAudioTracks() { return this.tracks.filter((t) => t.kind === "audio"); }
}

class FakeChannel {
  readyState = "connecting";
  sent: unknown[] = [];
  onmessage?: (event: { data: string }) => void;
  onclose?: () => void;
  constructor(readonly label: string) {}
  send(data: string) { this.sent.push(JSON.parse(data)); }
  close() {
    if (this.readyState === "closed") return;
    this.readyState = "closed";
    queueMicrotask(() => this.onclose?.());
  }
  emit(event: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(event) }); }
}

class FakePeer extends EventTarget {
  iceGatheringState = "new";
  connectionState = "new";
  localDescription?: { type: string; sdp: string };
  remote?: { type: string; sdp: string };
  tracks: FakeTrack[] = [];
  channel?: FakeChannel;
  closed = false;
  ontrack?: (event: { track: FakeTrack; streams: FakeStream[] }) => void;
  onconnectionstatechange?: () => void;
  constructor() { super(); peers.push(this); }
  addTrack(track: FakeTrack) { this.tracks.push(track); }
  createDataChannel(label: string) { return (this.channel = new FakeChannel(label)); }
  async createOffer() { return { type: "offer", sdp: "offer-sdp" }; }
  async setLocalDescription(description: { type: string; sdp: string }) {
    this.localDescription = description;
    setTimeout(() => { this.iceGatheringState = "complete"; this.dispatchEvent(new Event("icegatheringstatechange")); }, 0);
  }
  async setRemoteDescription(description: { type: string; sdp: string }) { this.remote = description; }
  close() { this.closed = true; this.channel?.close(); }
}

class FakeAnalyser {
  fftSize = 0;
  stream?: FakeStream;
  getFloatTimeDomainData(buffer: Float32Array) { buffer.fill(samples.get(this.stream!) ?? 0); }
}

class FakeAudioContext {
  closed = false;
  constructor() { contexts.push(this); }
  async resume() {}
  async close() { this.closed = true; }
  createMediaStreamSource(stream: FakeStream) {
    return { connect: (analyser: FakeAnalyser) => { analyser.stream = stream; } };
  }
  createAnalyser() { return new FakeAnalyser(); }
  silent = new FakeStream();
  gain = { gain: { value: 1 }, connect: vi.fn() };
  createGain() { return this.gain; }
  createOscillator() { return { connect: vi.fn(), start: vi.fn() }; }
  createMediaStreamDestination() { return { stream: this.silent }; }
}

let peers: FakePeer[];
let contexts: FakeAudioContext[];
let samples: Map<FakeStream, number>;
let microphone: FakeStream;
let getUserMedia: ReturnType<typeof vi.fn>;
let play: ReturnType<typeof vi.fn>;
let calls: { exchange: string[]; events: Record<string, unknown>[]; failed: string[]; levels: [number, number][] };

function callbacks(answer: () => Promise<string> = async () => "answer-sdp"): LiveMediaCallbacks {
  return {
    exchange: (sdp) => { calls.exchange.push(sdp); return answer(); },
    event: (event) => calls.events.push(event),
    failed: (message) => calls.failed.push(message),
    level: (input, output) => calls.levels.push([input, output]),
  };
}

const flush = () => vi.advanceTimersByTimeAsync(0);

async function connected(media: LiveMedia) {
  const ready = media.start();
  await flush();
  const peer = peers[0];
  peer.channel!.readyState = "open";
  peer.channel!.emit({ type: "session.started", session: { id: "live_1" } });
  await ready;
  return peer;
}

beforeEach(() => {
  vi.useFakeTimers();
  peers = [];
  contexts = [];
  samples = new Map();
  microphone = new FakeStream();
  calls = { exchange: [], events: [], failed: [], levels: [] };
  getUserMedia = vi.fn(async () => microphone);
  play = vi.fn(async () => {});
  Object.defineProperty(navigator, "mediaDevices", { configurable: true, value: { getUserMedia } });
  vi.stubGlobal("RTCPeerConnection", FakePeer);
  vi.stubGlobal("AudioContext", FakeAudioContext);
  vi.stubGlobal("MediaStream", FakeStream);
  vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(play as never);
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  Reflect.deleteProperty(navigator, "mediaDevices");
});

function released(peer?: FakePeer) {
  expect(microphone.tracks.every((t) => t.stopped)).toBe(true);
  if (peer) expect(peer.closed).toBe(true);
  expect(contexts.every((c) => c.closed)).toBe(true);
}

test("negotiates over oai-events, resolves on session.started and forwards raw events", async () => {
  const media = new LiveMedia(callbacks());
  let started = false;
  const ready = media.start().then(() => { started = true; });
  await flush();
  const peer = peers[0];
  expect(getUserMedia).toHaveBeenCalledWith({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
  expect(peer.tracks).toEqual(microphone.tracks);
  expect(peer.channel!.label).toBe("oai-events");
  expect(calls.exchange).toEqual(["offer-sdp"]);
  expect(peer.remote).toEqual({ type: "answer", sdp: "answer-sdp" });
  peer.channel!.readyState = "open";
  expect(media.send({ type: "session.update" })).toBe(false);
  expect(started).toBe(false);

  const delegation = { type: "session.delegation.created", delegation: { id: "d1" } };
  peer.channel!.emit({ type: "session.started", session: { id: "live_1" } });
  peer.channel!.emit({ type: "session.output_transcript.delta", delta: "Hi" });
  peer.channel!.emit(delegation);
  await ready;
  expect(started).toBe(true);
  expect(calls.events.map((e) => e.type)).toEqual(["session.started", "session.output_transcript.delta", "session.delegation.created"]);
  expect(calls.events[2]).toEqual(delegation);

  expect(media.send({ type: "session.update", session: {} })).toBe(true);
  expect(peer.channel!.sent).toEqual([{ type: "session.update", session: {} }]);
  media.mute(true);
  expect(microphone.tracks[0].enabled).toBe(false);
  media.mute(false);
  expect(microphone.tracks[0].enabled).toBe(true);
  expect(calls.failed).toEqual([]);
});

test("plays the remote track once, reports throttled levels and retries blocked autoplay on a gesture", async () => {
  play.mockRejectedValueOnce(new DOMException("blocked", "NotAllowedError"));
  const media = new LiveMedia(callbacks());
  const peer = await connected(media);
  const remote = new FakeStream();
  peer.ontrack!({ track: remote.tracks[0], streams: [remote] });
  await flush();
  expect(play).toHaveBeenCalledTimes(1);
  document.dispatchEvent(new Event("pointerdown"));
  document.dispatchEvent(new Event("keydown"));
  await flush();
  expect(play).toHaveBeenCalledTimes(2);

  samples.set(microphone, 0.1);
  samples.set(remote, 0.5);
  calls.levels = [];
  await vi.advanceTimersByTimeAsync(LEVEL_INTERVAL_MS * 3);
  expect(calls.levels).toHaveLength(3);
  expect(calls.levels[0][0]).toBeCloseTo(0.4);
  expect(calls.levels[0][1]).toBe(1);
  media.mute(true);
  await vi.advanceTimersByTimeAsync(LEVEL_INTERVAL_MS);
  expect(calls.levels.at(-1)![0]).toBe(0);
  media.close();
});

test("reports a denied microphone and an unsupported window", async () => {
  getUserMedia.mockRejectedValueOnce(new DOMException("no", "NotAllowedError"));
  await expect(new LiveMedia(callbacks()).start()).rejects.toThrow("Microphone access was denied");
  expect(calls.failed).toEqual(["Microphone access was denied"]);
  expect(peers).toHaveLength(0);
  expect(contexts[0].closed).toBe(true);

  Reflect.deleteProperty(navigator, "mediaDevices");
  await expect(new LiveMedia(callbacks()).start()).rejects.toThrow("Voice is not supported in this window");
});

test("close during the microphone prompt stops the late stream without a failure", async () => {
  let grant!: (stream: FakeStream) => void;
  getUserMedia.mockImplementationOnce(() => new Promise((resolve) => { grant = resolve; }));
  const media = new LiveMedia(callbacks());
  const ready = media.start();
  media.close();
  await expect(ready).rejects.toMatchObject({ name: "AbortError" });
  grant(microphone);
  await flush();
  released();
  expect(peers).toHaveLength(0);
  expect(calls.failed).toEqual([]);
});

test("close during the exchange tears down and ignores the late answer", async () => {
  let answer!: (sdp: string) => void;
  const media = new LiveMedia(callbacks(() => new Promise((resolve) => { answer = resolve; })));
  const ready = media.start();
  await flush();
  media.close();
  await expect(ready).rejects.toMatchObject({ name: "AbortError" });
  answer("answer-sdp");
  await flush();
  released(peers[0]);
  expect(peers[0].remote).toBeUndefined();
  expect(calls.failed).toEqual([]);
  expect(calls.levels).toEqual([]);
});

test("times out when session.started never arrives", async () => {
  const media = new LiveMedia(callbacks());
  const ready = media.start();
  const outcome = expect(ready).rejects.toThrow("Voice session did not start in time");
  await vi.advanceTimersByTimeAsync(START_TIMEOUT_MS);
  await outcome;
  expect(calls.failed).toEqual(["Voice session did not start in time"]);
  released(peers[0]);
});

test("a startup error fails the start; a later error is only forwarded", async () => {
  const media = new LiveMedia(callbacks());
  const ready = media.start();
  await flush();
  peers[0].channel!.emit({ type: "error", error: { message: "Invalid session" } });
  await expect(ready).rejects.toThrow("Invalid session");
  expect(calls.failed).toEqual(["Invalid session"]);

  peers = [];
  calls.failed = [];
  const live = new LiveMedia(callbacks());
  const peer = await connected(live);
  peer.channel!.emit({ type: "error", error: { code: "responses_validation_failed", message: "bad tool" } });
  expect(peer.closed).toBe(false);
  expect(calls.events.at(-1)).toMatchObject({ type: "error" });
  expect(calls.failed).toEqual([]);
  live.close();
});

test("session.closed ends quietly; a dropped channel fails", async () => {
  const media = new LiveMedia(callbacks());
  const peer = await connected(media);
  peer.channel!.emit({ type: "session.closed", usage: {} });
  await flush();
  released(peer);
  expect(calls.events.at(-1)).toMatchObject({ type: "session.closed" });
  expect(calls.failed).toEqual([]);

  peers = [];
  microphone = new FakeStream();
  getUserMedia.mockResolvedValueOnce(microphone);
  const dropped = new LiveMedia(callbacks());
  const second = await connected(dropped);
  second.channel!.close();
  await flush();
  expect(calls.failed).toEqual(["Voice connection closed"]);
  released(second);
});

test("close sends session.close, releases everything and goes silent", async () => {
  const media = new LiveMedia(callbacks());
  const peer = await connected(media);
  const channel = peer.channel!;
  media.close();
  expect(channel.sent).toEqual([{ type: "session.close" }]);
  released();
  expect(peer.closed).toBe(false);
  channel.emit({ type: "session.closed" });
  released(peer);
  const events = calls.events.length;
  channel.emit({ type: "session.output_transcript.delta", delta: "late" });
  calls.levels = [];
  await vi.advanceTimersByTimeAsync(LEVEL_INTERVAL_MS * 2);
  expect(calls.events).toHaveLength(events);
  expect(calls.levels).toEqual([]);
  expect(calls.failed).toEqual([]);
  expect(media.send({ type: "x" })).toBe(false);
});

test("End stops the microphone even if the close event cannot be sent", async () => {
  const media = new LiveMedia(callbacks());
  const peer = await connected(media);
  peer.channel!.send = () => { throw new DOMException("buffer full", "OperationError"); };
  media.close();
  released(peer);
});

test("voice preview sends silence without microphone permission", async () => {
  const media = new LiveMedia(callbacks(), { preview: true });
  const peer = await connected(media);
  expect(getUserMedia).not.toHaveBeenCalled();
  expect(peer.tracks).toEqual(contexts[0].silent.tracks);
  expect(contexts[0].gain.gain.value).toBe(0);
  media.close();
  await vi.advanceTimersByTimeAsync(2000);
  expect(peer.closed).toBe(true);
});
