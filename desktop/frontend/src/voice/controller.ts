import { effect, signal } from "@preact/signals";
import { generation, onUpdate } from "../bridge/events";
import { HistoryAfter, Receipt, requestID, scoped, Snapshot } from "../bridge/wails";
import { activeProfileId, activeStore, connection } from "../state/profile";
import { pageRows, type TranscriptPage } from "../transcript/completeness";
import { chatStore, refreshChat } from "../transcript/resident-chat";
import { collect, Speech } from "./delegation";
import { savedFrames } from "./history";
import type { Receipt as Admission, ResidentChangedPayload } from "../bridge/types";
import { stopPreview } from "./preview";
import { LiveMedia } from "./media";

export interface VoiceState {
  title: string;
  conversationID: string;
  started: number;
  phase: "connecting" | "listening" | "speaking" | "error";
  error: string;
  muted: boolean;
  level: number;
  tasks: { id: string; text: string; status: string }[];
}

export const voice = signal<VoiceState | null>(null);
let current: Call | undefined;

/** epoch is the Resident epoch the call is bound to; 0 for an ordinary conversation. */
export function startVoice(profile: string, conversationID: string, title: string, epoch = 0) {
  if (current || activeProfileId.peek() !== profile || (epoch && connection.peek() === "reconnecting")) return;
  stopPreview();
  voice.value = { title, conversationID, started: Date.now(), phase: "connecting", error: "", muted: false, level: 0, tasks: [] };
  current = new Call(profile, conversationID, epoch);
  void current.start();
}

export function endVoice() {
  const saved = current?.close();
  voice.value = null;
  return saved;
}

export function toggleMute() {
  current?.mute();
}

type Frame = { start_ms: number; end_ms: number } & (
  | { speaker: "owner" | "assistant"; text: string }
  | { speaker: "delegation"; request_id: string }
);

class Call {
  private readonly generation = generation.peek();
  private readonly id = requestID();
  private readonly speech = new Speech();
  private readonly requests = new Map<string, string>();
  private readonly delivered = new Set<string>();
  /** Resident chat input message IDs of this call's delegations. */
  private readonly inputs = new Map<number, string>();
  private readonly media: LiveMedia;
  private dispose?: () => void;
  private cursor = 0;
  private reading = false;
  private dirty = false;
  private readonly handoffs = new Set<ReturnType<typeof setTimeout>>();
  private lastOutput = 0;
  private buffer: Frame[] = [];
  private submitting = Promise.resolve();
  private seq = 0;
  private savedCount = 0;
  private started = Date.now();
  private saving = Promise.resolve();
  private flushTimer?: ReturnType<typeof setTimeout>;
  private residentOff = false;

  constructor(private profile: string, private conversation: string, private epoch: number) {
    this.media = new LiveMedia({
      exchange: async sdp => {
        const snap = await Snapshot(profile, conversation, 1);
        if (current !== this) throw new Error("Call ended");
        this.cursor = snap.rows.at(-1)?.id ?? 0;
        return scoped<string>("VoiceSession", profile, conversation, sdp, epoch).catch(e => {
          throw new Error(e.message || "Voice session unavailable");
        });
      },
      event: e => this.event(e),
      failed: message => this.close(message),
      level: (input, output) => this.level(input, output),
    });
  }

  async start() {
    const off = onUpdate(({ profile_id, event, state }) => {
      if (profile_id && profile_id !== this.profile) return;
      // Without the stream a Stop of the Resident could not reach this call.
      if (this.epoch && state === "reconnecting") { this.close("Lost the connection to Stead. The call ended."); return; }
      const here = event?.conversation_id === this.conversation;
      if (here && event.kind === "resident.changed" && this.ended(event.payload as ResidentChangedPayload)) return;
      if (state === "connected" || event?.kind === "resync" ||
          (here && (event.kind === "run.finished" || (this.epoch && event.kind === "resident.reply")))) void this.refresh();
    });
    const stop = effect(() => {
      if (generation.value !== this.generation || activeProfileId.value !== this.profile) endVoice();
      else this.ended(activeStore.value.conversations.value.find(c => c.id === this.conversation)?.resident);
    });
    window.addEventListener("pagehide", endVoice);
    this.dispose = () => { off(); stop(); window.removeEventListener("pagehide", endVoice); };
    try {
      await this.media.start();
      this.started = Date.now();
      this.update({ phase: "listening", started: this.started });
    } catch (e) {
      this.close(e instanceof Error ? e.message : "Could not start voice");
    }
  }

  /** ended closes a Resident call once its Resident is no longer On at the call's epoch. */
  private ended(resident: ResidentChangedPayload | undefined) {
    if (!this.epoch || !resident || (resident.mode === "on" && resident.epoch === this.epoch)) return false;
    this.residentOff = true;
    this.close("The Resident is no longer on. The call ended.");
    return true;
  }

  close(error = "") {
    if (current !== this) return;
    current = undefined;
    this.dispose?.();
    for (const timer of this.handoffs) clearTimeout(timer);
    this.media.close();
    this.flush();
    voice.value = error ? { ...voice.peek()!, error, phase: "error", level: 0 } : null;
    return this.saving;
  }

  private update(patch: Partial<VoiceState>) {
    if (current === this) voice.value = { ...voice.peek()!, ...patch };
  }

  mute() {
    const muted = !voice.peek()!.muted;
    this.media.mute(muted);
    this.update({ muted });
  }

  private level(input: number, output: number) {
    if (current !== this || voice.peek()!.phase === "connecting") return;
    const now = Date.now();
    if (output > 0.035) this.lastOutput = now;
    const speaking = now - this.lastOutput < 650;
    this.update({ level: speaking ? output : input, phase: speaking ? "speaking" : "listening" });
  }

  private event(e: Record<string, unknown>) {
    if (current !== this) return;
    if (e.type === "session.closed") { this.close(); return; }
    if (e.type === "error") { this.update({ error: "The voice service rejected an update. Check chat for replies." }); return; }
    const owner = e.type === "session.input_transcript.delta";
    if (owner || e.type === "session.output_transcript.delta") {
      if (typeof e.delta !== "string" || !e.delta) return;
      if (typeof e.end_ms !== "number") return;
      if (!owner) this.lastOutput = Date.now();
      this.speech.add(owner, e.delta, e.end_ms);
      if (typeof e.start_ms === "number") {
        this.record({ speaker: owner ? "owner" : "assistant", text: e.delta, start_ms: e.start_ms, end_ms: e.end_ms });
      }
    } else if (e.type === "session.delegation.created") {
      const d = e.delegation as { id?: unknown; target?: unknown } | undefined;
      if (d?.target !== "client" || typeof d.id !== "string" || !d.id) return;
      const id = d.id, offset = e.offset_ms;
      if (typeof offset !== "number" || !this.speech.reserve(id)) return;
      // Allow the last 200 ms transcription frame to arrive after the handoff.
      const timer = setTimeout(() => {
        this.handoffs.delete(timer);
        // Serialize admission, not execution: two rapid requests must not send
        // the same prior dialogue while the first receipt is in flight.
        this.submitting = this.submitting.then(async () => {
          if (current !== this) return;
          const request = this.speech.take(offset);
          if (request) await this.delegate(id, request);
          else this.send(id, "No new owner speech was available. Ask the owner to repeat the request.", true);
        });
      }, 250);
      this.handoffs.add(timer);
    }
  }

  private record(frame: Frame) {
    frame.start_ms = Math.round(frame.start_ms);
    frame.end_ms = Math.round(frame.end_ms);
    const last = this.buffer.at(-1);
    if (last && last.speaker !== "delegation" && last.speaker === frame.speaker && last.end_ms === frame.start_ms) {
      last.text += frame.text;
      last.end_ms = frame.end_ms;
    } else {
      this.buffer.push(frame);
    }
    this.flushTimer ??= setTimeout(() => this.flush(), 800);
  }

  private flush() {
    clearTimeout(this.flushTimer);
    this.flushTimer = undefined;
    if (!this.buffer.length) return;
    const frames = this.buffer, seq = this.seq++;
    this.buffer = [];
    this.saving = this.saving.then(async () => {
      if (generation.peek() !== this.generation) return;
      await scoped<boolean>("AppendVoice", this.profile, this.conversation, this.id, seq, frames, this.epoch);
      this.savedCount += frames.length;
      savedFrames(this.profile, this.conversation, this.id, this.started, frames, this.savedCount);
    }).catch(e => {
      // The final frames of a call the Resident ended are refused; keep that reason.
      if (this.residentOff && e?.code === "read_only") return;
      const error = e?.code === "too_large" ? "Transcript limit reached. Start another call." : "Could not save the voice transcript. Check the connection.";
      if (current === this) this.close(error);
      else if (!current && generation.peek() === this.generation) voice.value = { title: "Voice", conversationID: this.conversation, started: Date.now(), phase: "error", error, muted: false, level: 0, tasks: [] };
    });
  }

  private send(id: string, content: string, speak = false) {
    if (current !== this) return;
    const type = speak ? "session.commentary.append" : "session.thinking.append";
    if (!this.media.send({ type, event_id: requestID(), delegation_id: id, content })) this.close("Voice connection lost");
  }

  private status(id: string, status: string) {
    if (current !== this) return;
    this.update({ tasks: voice.peek()!.tasks.map(t => t.id === id ? { ...t, status } : t) });
  }

  private async delegate(id: string, request: { text: string; prior: string; offset: number }) {
    const key = requestID();
    this.requests.set(key, id);
    this.update({ tasks: [...voice.peek()!.tasks, { id, text: request.text, status: "Sending" }] });
    try {
      const receipt = await scoped<Admission>("SubmitVoice", this.profile, key, this.conversation, request.text, request.prior, this.epoch)
        .catch(() => {
          if (current !== this) throw new Error("Call ended");
          return Receipt(this.profile, key);
        });
      if (current !== this) return;
      if (receipt.status === "accepted" || receipt.status === "settled") {
        this.speech.accepted(request.offset);
        this.record({ speaker: "delegation", start_ms: request.offset, end_ms: request.offset, request_id: key });
      }
      if (current !== this || voice.peek()!.tasks.find(t => t.id === id)?.status !== "Sending") return;
      if (receipt.status === "rejected") {
        this.status(id, "Rejected");
        this.send(id, "The request was rejected.", true);
      } else if (receipt.status === "pending") {
        this.status(id, "Unconfirmed");
        this.send(id, "Submission pending. No result yet.");
      } else {
        this.status(id, "Waiting");
        this.send(id, "Request received. No result yet.");
        void this.refresh();
      }
    } catch {
      if (current !== this || voice.peek()!.tasks.find(t => t.id === id)?.status !== "Sending") return;
      this.status(id, "Unconfirmed");
      this.send(id, "Could not confirm submission. Check chat before trying again.", true);
    }
  }

  private async refresh() {
    if (!this.requests.size) return;
    this.dirty = true;
    if (this.reading) return;
    this.reading = true;
    try {
      while (this.dirty && current === this) {
        this.dirty = false;
        await (this.epoch ? this.readChat() : this.readRuns());
      }
    } catch {
      this.update({ error: "Could not read agent replies. Check chat." });
    } finally {
      this.reading = false;
    }
  }

  private async readRuns() {
    const page = await collect(this.cursor, cursor => {
      if (current !== this) throw new Error("Call ended");
      return HistoryAfter(this.profile, this.conversation, cursor, pageRows) as Promise<TranscriptPage>;
    });
    if (current !== this) return;
    this.update({ error: "" });
    this.cursor = page.cursor;
    for (const [runID, run] of page.runs) {
      const id = run.request && this.requests.get(run.request);
      if (!id || !run.status || run.status === "running" || this.delivered.has(runID)) continue;
      this.delivered.add(runID);
      if (run.mixed) {
        this.status(id, "See chat");
        this.send(id, "The reply also covers another request. Please check the chat.", true);
        continue;
      }
      if (run.status !== "completed") {
        this.status(id, run.status);
        this.send(id, `The agent run was ${run.status}. Check chat for details.`, true);
      } else if (run.answer?.trim()) {
        this.status(id, "Reply");
        this.send(id, spokenExcerpt(run.answer), true);
      } else this.status(id, "No reply");
    }
  }

  // The Resident answers in its chat, possibly in a later run. Only local
  // items that target this call's own inputs are relayed, each once.
  private async readChat() {
    const chat = chatStore(this.profile, this.conversation);
    await refreshChat(chat);
    if (current !== this) return;
    if (chat.error.value) throw new Error(chat.error.value);
    this.update({ error: "" });
    const items = chat.items.value;
    const answered = new Set(items.filter(i => i.kind !== "input" && i.audience === "local").map(i => i.target_message_id));
    for (const item of items) {
      const id = item.kind === "input" && item.source?.request_id && this.requests.get(item.source.request_id);
      if (id && item.message_id) this.inputs.set(item.message_id, id);
    }
    for (const item of items) {
      const id = item.audience === "local" && this.inputs.get((item.kind === "input" ? item.message_id : item.target_message_id) ?? 0);
      if (!id || this.delivered.has(item.key)) continue;
      const text = item.text?.text?.trim() ?? "";
      if (item.kind === "input") {
        if (item.outcome === "silent" || item.outcome === "unsent") {
          this.delivered.add(item.key);
          this.status(id, "No reply");
          this.send(id, "The agent chose not to reply.");
        } else if (item.outcome === "failed" || item.outcome === "cancelled" || item.outcome === "interrupted") {
          this.delivered.add(item.key);
          this.status(id, item.outcome);
          this.send(id, `The agent run was ${item.outcome}. Check chat for details.`, true);
        } else if (item.outcome === "replied" && !answered.has(item.message_id)) {
          // The run is over and its reply went to a newer input of the same run.
          this.delivered.add(item.key);
          this.status(id, "See chat");
          this.send(id, "The reply also covers another request. Please check the chat.", true);
        }
      } else if (item.kind === "reaction") {
        this.delivered.add(item.key);
        this.status(id, "Reacted");
        this.send(id, `The agent reacted with :${text}: and sent no text.`);
      } else if (text) {
        this.delivered.add(item.key);
        this.status(id, "Reply");
        this.send(id, spokenExcerpt(text), true);
      }
    }
  }
}

// 500 tokens per append. Bound by bytes even for arbitrary code or Unicode.
function spokenExcerpt(text: string) {
  const bytes = new TextEncoder().encode(text);
  if (bytes.length <= 480) return text;
  const start = new TextDecoder().decode(bytes.subarray(0, 450), { stream: true });
  const sentence = start.match(/^.*[.!?](?=\s)/s)?.[0];
  return (sentence || start.replace(/\s+\S*$/, "") + "…") + " (more in chat)";
}
