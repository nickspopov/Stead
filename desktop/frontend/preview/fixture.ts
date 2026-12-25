// Fixture daemon for the preview: an in-memory stand-in for the bound Go App
// (desktop/bindings.go) and the Wails runtime. It answers the same Reply
// envelopes as the real bridge and emits "stead:update" envelopes.

import type { BoundedText, Conversation, Envelope, EventKind, Queue, RunState, Step } from "../src/bridge/types";
import type { Source, TranscriptRow } from "../src/transcript/completeness";
import type { Attachment } from "../src/transcript/step";
import type { QueueItem } from "../src/work/api";

export const generation = 1;
export const profileId = "default";

/** A transcript row before the daemon gives it message ids and a time. */
export type Spec =
  | { t: "owner"; text: string; via?: "slack"; goal?: boolean; attachments?: Attachment[] }
  | { t: "assistant"; text: string }
  | { t: "step"; code: string; stdout?: string; stderr?: string; value?: string; error?: string; ms?: number; running?: boolean }
  | { t: "host"; event: string; text: string }
  | { t: "subagent"; name: string; id: string; status: string; text: string; update?: boolean }
  | { t: "agent"; relation: string; name: string; text: string }
  | { t: "job"; job_kind: "job" | "heartbeat"; name: string; text: string };

export interface Run {
  id: string;
  status: RunState["status"];
  rows: Spec[];
}

export interface ConversationData {
  meta: Conversation;
  rows: TranscriptRow[];
  runs: RunState[];
  queue: Queue & { items: QueueItem[] };
}

export const bt = (text: string): BoundedText => ({ text, bytes: new TextEncoder().encode(text).length });

const source = (spec: Spec): Source | undefined => {
  switch (spec.t) {
    case "owner":
      return { kind: "owner", via: spec.via, goal: spec.goal };
    case "host":
      return { kind: "host", event: spec.event };
    case "subagent":
      return { kind: "subagent", id: spec.id, name: spec.name, status: spec.status, update: spec.update };
    case "agent":
      return { kind: "agent", relation: spec.relation, name: spec.name };
    case "job":
      return { kind: "job", job_kind: spec.job_kind, name: spec.name };
    default:
      return undefined;
  }
};

export class Daemon {
  /** Fixture call accounting: probes wait until the app has no call in flight. */
  readonly calls = { inflight: 0, last: 0, done: new Set<string>() };
  private nextId = 1000;
  private seq = 0;
  private handlers: ((e: Envelope) => void)[] = [];
  readonly conversations = new Map<string, ConversationData>();

  addConversation(meta: Conversation, runs: Run[] = [], startedAt = Date.now() - 3600_000, gapMs = 25_000): ConversationData {
    const data: ConversationData = { meta, rows: [], runs: [], queue: { pending: 0, steer_pending: 0, items: [] } };
    this.conversations.set(meta.id, data);
    let at = startedAt;
    for (const run of runs) {
      data.runs.push({ id: run.id, status: run.status, started_at: new Date(at).toISOString() });
      for (const spec of run.rows) {
        this.row(data, spec, run.id, at);
        at += gapMs;
      }
    }
    return data;
  }

  /** row commits one spec: a step takes two ids (call and result) unless it is still running. */
  private row(data: ConversationData, spec: Spec, runId: string, at: number): TranscriptRow {
    const id = this.nextId++;
    const base = { id, run_id: runId, created_at: new Date(at).toISOString() };
    let row: TranscriptRow;
    if (spec.t === "step") {
      const step: Step = { call_id: `call_${id}`, tool_name: "python_repl", code: bt(spec.code), status: "running" };
      row = { ...base, kind: "step", step };
      if (!spec.running) {
        this.finish(row, spec);
      }
    } else if (spec.t === "assistant") {
      row = { ...base, kind: "assistant", text: bt(spec.text) };
    } else {
      row = { ...base, kind: "user", text: bt(spec.text), source: source(spec), ...(spec.t === "owner" && spec.attachments ? { attachments: spec.attachments } : {}) };
    }
    data.rows.push(row);
    return row;
  }

  private finish(row: TranscriptRow, spec: Extract<Spec, { t: "step" }>): void {
    const step = row.step!;
    step.result_message_id = this.nextId++;
    step.status = spec.error ? "error" : "ok";
    step.duration_ms = spec.ms ?? 400;
    for (const field of ["stdout", "stderr", "value", "error"] as const) {
      if (spec[field]) {
        step[field] = bt(spec[field]!);
      }
    }
  }

  on(fn: (e: Envelope) => void): () => void {
    this.handlers.push(fn);
    return () => this.handlers.splice(this.handlers.indexOf(fn), 1);
  }

  /** emit sends an event of the preview profile, or of another agent sharing this fixture's conversations. */
  emit(conversationId: string, kind: EventKind, payload: unknown, profile = profileId): void {
    const seq = ++this.seq;
    const envelope: Envelope = { generation, profile_id: profile, event: { seq, cursor: String(seq), profile_id: profile, conversation_id: conversationId, kind, payload } };
    this.handlers.forEach((h) => h(structuredClone(envelope)));
  }

  /** append commits a spec now and emits what the daemon would; a running step also emits tool.started. */
  append(conversationId: string, spec: Spec): TranscriptRow {
    const data = this.conversations.get(conversationId)!;
    const runId = data.meta.last_run?.id ?? "run-live";
    const row = this.row(data, spec, runId, Date.now());
    data.meta.last_activity_at = row.created_at;
    if (spec.t === "step" && spec.running) {
      this.emit(conversationId, "tool.started", { run_id: runId, call_id: row.step!.call_id, tool_name: "python_repl" });
    }
    this.emit(conversationId, "message.appended", { id: row.step?.result_message_id ?? row.id });
    return row;
  }

  /** complete finishes a running step with its result and emits tool.finished. */
  complete(conversationId: string, row: TranscriptRow, spec: Extract<Spec, { t: "step" }>): void {
    this.finish(row, spec);
    const step = row.step!;
    this.emit(conversationId, "tool.finished", { run_id: row.run_id, call_id: step.call_id, tool_name: "python_repl", status: step.status === "error" ? "error" : "ok", duration_ms: step.duration_ms });
    this.emit(conversationId, "message.appended", { id: step.result_message_id });
  }

  /** setRunning starts or finishes the conversation's live run, as run.started / run.finished would. */
  setRunning(conversationId: string, on: boolean): void {
    const data = this.conversations.get(conversationId)!;
    const runId = data.meta.last_run?.id ?? "run-live";
    const status: RunState["status"] = on ? "running" : "completed";
    const now = new Date().toISOString();
    data.meta.active = on;
    data.meta.last_run = { id: runId, status, started_at: data.meta.last_run?.started_at ?? now, ...(on ? {} : { finished_at: now }) };
    const run = data.runs.find((r) => r.id === runId);
    if (run) {
      run.status = status;
    } else {
      data.runs.push({ id: runId, status, started_at: now });
    }
    this.emit(conversationId, on ? "run.started" : "run.finished", { run_id: runId, status });
  }

  /** connection emits a stream state envelope (the bridge sends these on drop and reconnect). */
  connection(state: "connected" | "reconnecting"): void {
    this.handlers.forEach((h) => h({ generation, state }));
  }

  private ids(row: TranscriptRow): number[] {
    return [row.id, row.step?.result_message_id ?? row.id];
  }

  snapshot(conversationId: string, limit: number) {
    const data = this.conversations.get(conversationId)!;
    const rows = data.rows.slice(-limit);
    return { version: String(this.seq), conversation: data.meta, queue: data.queue, rows, has_more: data.rows.length > rows.length, runs: data.runs };
  }

  before(conversationId: string, beforeId: number, limit: number) {
    const data = this.conversations.get(conversationId)!;
    const older = data.rows.filter((r) => r.id < beforeId);
    return this.page(data, older.slice(-limit), older.length > limit);
  }

  after(conversationId: string, afterId: number, limit: number) {
    const data = this.conversations.get(conversationId)!;
    const newer = data.rows.filter((r) => Math.max(...this.ids(r)) > afterId);
    return this.page(data, newer.slice(0, limit), newer.length > limit);
  }

  private page(data: ConversationData, rows: TranscriptRow[], more: boolean) {
    const ids = rows.flatMap((r) => this.ids(r));
    return {
      conversation_id: data.meta.id,
      rows,
      has_more: more,
      runs: data.runs,
      ...(ids.length ? { oldest_id: Math.min(...ids), newest_id: Math.max(...ids) } : {}),
    };
  }
}

type Bound = (...args: unknown[]) => Promise<unknown>;

/**
 * install puts the fixture App and runtime on window. Methods without a
 * fixture answer an "unsupported" error and log it, so a probe sees the gap.
 */
export function install(daemon: Daemon, methods: Record<string, (...args: any[]) => unknown>): void {
  const reply = (data: unknown, profile: string) => Promise.resolve({ generation, profile_id: profile, data: structuredClone(data) });
  const daemonWide = new Set(["Profiles", "Info", "Models", "HostResources", "SignIn", "StartSignIn", "CancelSignIn", "OpenSignIn", "CreateProfile", "RenameProfile", "ProfileLifecycle", "ArchiveProfile"]);
  const raw = new Set(["Home", "ChooseHome", "KnownHomes", "AttachHome", "ChooseDirectory", "ChooseFiles", "OpenURL", "OpenBoardURL", "NotificationStatus", "SetNotifications", "SetNotificationPreviews", "WindowAlwaysOnTop"]);
  const App = new Proxy({} as Record<string, Bound>, {
    get(_target, name: string): Bound {
      return async (...args: unknown[]) => {
        const fn = methods[name];
        if (!fn) {
          console.warn(`preview: no fixture for App.${name}`);
          throw JSON.stringify({ code: "unsupported", message: `The preview has no fixture for ${name}.`, retryable: false });
        }
        daemon.calls.inflight++;
        try {
          const data = await fn(...args);
          return raw.has(name) ? data : reply(data, daemonWide.has(name) ? "" : String(args[0]));
        } finally {
          daemon.calls.inflight--;
          daemon.calls.last = performance.now();
          daemon.calls.done.add(name);
        }
      };
    },
  });
  const handlers = new Map<string, ((data: unknown) => void)[]>();
  window.go = { main: { App } };
  window.runtime = {
    EventsOn(name, callback) {
      const list = handlers.get(name) ?? [];
      list.push(callback);
      handlers.set(name, list);
      return () => list.splice(list.indexOf(callback), 1);
    },
  };
  daemon.on((envelope) => (handlers.get("stead:update") ?? []).forEach((h) => h(envelope)));
}
