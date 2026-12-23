// FE-2 transcript data layer. A fake daemon emulates the API-4 read
// semantics of internal/localapi/apiserver/reads.go: global message ids (other
// conversations leave holes), steps keyed by call_id, before= pages that grow
// backwards to keep a step whole, after= pages that never split a step.
import { beforeEach, describe, expect, test } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { ApiEvent, Envelope, RunState } from "../src/bridge/types";
import { configureTranscriptAPI, idle, load, loadEarlier, loadGap, transcript, transcriptEnvelope, type TranscriptStore } from "../src/state/transcript";
import { keyOf, type GapItem, type RowItem, type TranscriptAPI, type TranscriptPage, type TranscriptRow, type TranscriptSnapshot } from "../src/transcript/completeness";

interface Msg {
  id: number;
  role: "user" | "assistant" | "tool";
  call?: string;
  /** Empty assistant text: read by a page, mapped to no row (reads.go rows()). */
  blank?: boolean;
  run?: string;
}

const conv = "c1";

class FakeDaemon {
  msgs: Msg[] = [];
  runs = new Map<string, RunState>();
  next = 1;
  extension = 64;
  calls: string[] = [];
  /** When set, replies wait for it; the read itself happens at request time. */
  gate: Promise<void> | null = null;
  private seq = 0;
  private callN = 0;
  events: ApiEvent[] = [];

  private append(m: Omit<Msg, "id">): Msg {
    const msg = { ...m, id: this.next };
    this.next += 1 + (this.next % 3); // ids of other conversations interleave
    this.msgs.push(msg);
    this.events.push(this.event("message.appended", { id: msg.id, role: msg.role, tool_call_id: msg.call }));
    return msg;
  }
  event(kind: ApiEvent["kind"], payload: unknown): ApiEvent {
    this.seq++;
    return { seq: this.seq, cursor: "i:" + this.seq, profile_id: "default", conversation_id: conv, kind, payload };
  }
  user(run?: string) {
    return this.append({ role: "user", run });
  }
  assistant(run?: string) {
    return this.append({ role: "assistant", run });
  }
  blank(run?: string) {
    return this.append({ role: "assistant", blank: true, run });
  }
  call(run?: string) {
    return this.append({ role: "assistant", call: "call_" + ++this.callN, run });
  }
  result(call: string, run?: string) {
    return this.append({ role: "tool", call, run });
  }
  /** step appends a call and its result. */
  step(run?: string) {
    const c = this.call(run);
    this.result(c.call!, run);
  }
  /** chat appends n messages: alternating user/step/assistant. */
  chat(n: number, run?: string) {
    const start = this.msgs.length;
    while (this.msgs.length - start < n) {
      const k = this.msgs.length % 3;
      if (k === 0) this.user(run);
      else if (k === 1 && this.msgs.length - start <= n - 3) {
        this.blank(run);
        this.step(run);
      }
      else this.assistant(run);
    }
  }
  drain(): ApiEvent[] {
    const out = this.events;
    this.events = [];
    return out;
  }

  rows(ms: Msg[]): TranscriptRow[] {
    const out: TranscriptRow[] = [];
    const steps = new Map<string, TranscriptRow>();
    for (const m of ms) {
      const meta = { run_id: m.run, created_at: "2026-11-26T10:00:00Z", source: { kind: m.role === "tool" ? "tool" : m.role === "user" ? "owner" : "assistant" } };
      if (m.role === "assistant" && m.call) {
        const row: TranscriptRow = { id: m.id, kind: "step", ...meta, step: { call_id: m.call, tool_name: "python_repl", code: { text: "x", bytes: 1 }, status: "running" } };
        steps.set(m.call, row);
        out.push(row);
      } else if (m.role === "tool") {
        let row = steps.get(m.call!);
        if (!row) {
          row = { id: m.id, kind: "step", ...meta, step: { call_id: m.call!, tool_name: "python_repl", code: { text: "", bytes: 0 }, status: "running" } };
          out.push(row);
        }
        row.step = { ...row.step!, status: "ok", result_message_id: m.id, value: { text: "1", bytes: 1 } };
      } else if (!m.blank) {
        out.push({ id: m.id, kind: m.role === "user" ? "user" : "assistant", ...meta, text: { text: "m" + m.id, bytes: 4 } });
      }
    }
    return out;
  }
  private runsOf(ms: Msg[]): RunState[] {
    const ids = [...new Set(ms.map((m) => m.run).filter(Boolean))] as string[];
    return ids.map((id) => this.runs.get(id) ?? { id, status: "running" });
  }
  private orphan(ms: Msg[]): boolean {
    const calls = new Set<string>();
    for (const m of ms) {
      if (m.role === "assistant" && m.call) calls.add(m.call);
      if (m.role === "tool" && !calls.has(m.call!)) return true;
    }
    return false;
  }
  private beforePage(before: number, limit: number) {
    const older = this.msgs.filter((m) => before === 0 || m.id < before);
    let ms = older.slice(-limit);
    let more = older.length > ms.length;
    for (let ext = 0; more && ext < this.extension && this.orphan(ms); ext += 8) {
      const prior = older.filter((m) => m.id < ms[0].id);
      ms = [...prior.slice(-8), ...ms];
      more = prior.length > 8;
    }
    return { ms, more };
  }
  private page(ms: Msg[], more: boolean): TranscriptPage {
    const ids = ms.length ? { oldest_id: ms[0].id, newest_id: ms[ms.length - 1].id } : {};
    return { conversation_id: conv, rows: this.rows(ms), has_more: more, ...ids, runs: this.runsOf(ms) };
  }
  private async reply<T>(value: T): Promise<T> {
    const json = JSON.parse(JSON.stringify(value)) as T;
    if (this.gate) await this.gate;
    return json;
  }
  api(): TranscriptAPI {
    return {
      snapshot: (limit) => {
        this.calls.push("snapshot");
        const { ms, more } = this.beforePage(0, limit);
        return this.reply({ rows: this.rows(ms), has_more: more, runs: this.runsOf(ms) } as unknown as TranscriptSnapshot);
      },
      before: (id, limit) => {
        this.calls.push("before:" + id);
        const { ms, more } = this.beforePage(id, limit);
        return this.reply(this.page(ms, more));
      },
      after: (id, limit) => {
        this.calls.push("after:" + id);
        const newer = this.msgs.filter((m) => m.id > id);
        let ms = newer.slice(0, limit);
        const last = ms[ms.length - 1];
        if (last?.role === "assistant" && last.call) {
          ms = newer.slice(0, ms.length + newer.slice(ms.length).findIndex((m) => m.call === last.call) + 1);
        }
        return this.reply(this.page(ms, newer.length > ms.length));
      },
    };
  }
}

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };

let daemon: FakeDaemon;
let api: TranscriptAPI;

beforeEach(() => {
  daemon = new FakeDaemon();
  api = daemon.api();
  configureTranscriptAPI(() => api);
  adopt(generation.value + 1); // a fresh generation drops stores of the previous test
});

const send = (e: ApiEvent) => transcriptEnvelope({ generation: generation.value, profile_id: e.profile_id, event: e });
const sendAll = (events: ApiEvent[]) => events.forEach(send);

/** Messages expected as items: one per message, a result folds into its call. */
function expectedKeys(d: FakeDaemon): string[] {
  const keys: string[] = [];
  const calls = new Set<string>();
  for (const m of d.msgs) {
    if (m.role === "tool") {
      if (!calls.has(m.call!)) keys.push("s:" + m.call);
      calls.add(m.call!);
    } else if (m.call) {
      keys.push("s:" + m.call);
      calls.add(m.call);
    } else if (!m.blank) {
      keys.push("m:" + m.id);
    }
  }
  return keys;
}

function rowItems(store: TranscriptStore): RowItem[] {
  return store.items.value.filter((i): i is RowItem => i.kind === "row");
}

function expectComplete(store: TranscriptStore) {
  const items = store.items.value;
  expect(items.filter((i) => i.kind === "gap")).toEqual([]);
  expect(items.map((i) => i.key)).toEqual(expectedKeys(daemon));
  const orders = items.map((i) => i.order);
  expect(orders).toEqual([...orders].sort((a, b) => a - b));
  for (const item of rowItems(store)) {
    if (item.row.kind === "step") expect(item.row.step!.status).toBe("ok");
  }
}

async function opened(): Promise<TranscriptStore> {
  const store = transcript("default", conv);
  await load(store);
  daemon.drain();
  return store;
}

describe("transcript completeness", () => {
  test("first load takes the snapshot and pages back on demand", async () => {
    daemon.chat(120);
    const store = await opened();
    expect(store.olderMore.value).toBe(true);
    while (store.olderMore.value) await loadEarlier(store);
    expectComplete(store);
    expect(store.newest.value).toBe(daemon.msgs[daemon.msgs.length - 1].id);
  });

  test("a 40-row burst during one fetch yields one item per message in id order", async () => {
    daemon.chat(5);
    const store = await opened();
    let release!: () => void;
    daemon.gate = new Promise((r) => (release = r));
    daemon.calls = [];
    daemon.user("r1");
    sendAll(daemon.drain()); // first catch-up is in flight, it read one row
    daemon.chat(39, "r1");
    sendAll(daemon.drain()); // 39 more events while it is in flight
    daemon.gate = null;
    release();
    await idle(store);
    expectComplete(store);
    expect(rowItems(store).length).toBe(expectedKeys(daemon).length);
    expect(daemon.calls.length).toBe(2); // the in-flight page plus one coalesced catch-up
  });

  test("after= pages that read only rowless messages still advance", async () => {
    daemon.chat(3);
    const store = await opened();
    for (let i = 0; i < 60; i++) daemon.blank();
    daemon.user();
    send(daemon.drain().at(-1)!); // one event, so only paging can reach the row
    await idle(store);
    expectComplete(store);
    expect(store.newest.value).toBe(daemon.msgs[daemon.msgs.length - 1].id);
  });

  test("a reconnect mid-run yields one item per message, no gap, and committed previews go", async () => {
    daemon.chat(20);
    const store = await opened();
    daemon.runs.set("r1", { id: "r1", status: "running", started_at: "2026-11-26T10:00:00Z" });
    daemon.user("r1");
    const c = daemon.call("r1");
    sendAll(daemon.drain());
    send(daemon.event("tool.started", { run_id: "r1", call_id: c.call, tool_name: "python_repl" }));
    await idle(store);
    expect(store.previews.value.has(c.call!)).toBe(true);
    // Stream lost: the run commits its result and 130 more rows unseen.
    daemon.result(c.call!, "r1");
    daemon.chat(130, "r1");
    daemon.drain();
    transcriptEnvelope({ generation: generation.value, state: "connected" });
    await idle(store);
    while (store.olderMore.value) await loadEarlier(store);
    expectComplete(store);
    expect(store.previews.value.size).toBe(0);
    expect(store.runs.value.get("r1")?.status).toBe("running");
    expect(daemon.calls).toContain("snapshot");
  });

  test("a tool pair straddling an after= page coalesces into one step at the call's id", async () => {
    daemon.chat(4);
    const store = await opened();
    const c = daemon.call("r1");
    sendAll(daemon.drain());
    await idle(store);
    expect(rowItems(store).at(-1)!.row.step!.status).toBe("running");
    daemon.result(c.call!, "r1");
    daemon.assistant("r1");
    sendAll(daemon.drain());
    await idle(store);
    expectComplete(store);
    const step = rowItems(store).find((i) => i.key === "s:" + c.call)!;
    expect(step.order).toBe(c.id);
    expect(step.row.step!.code.text).toBe("x");
  });

  test("a tool pair straddling a before= page coalesces into one step", async () => {
    daemon.extension = 0; // the call falls outside the page: an orphan result row
    daemon.chat(48);
    daemon.call();
    daemon.chat(1);
    const c = daemon.msgs[daemon.msgs.length - 2]; // the call before the last user
    daemon.result(c.call!);
    daemon.chat(48);
    const store = await opened();
    const orphan = rowItems(store).find((i) => i.key === "s:" + c.call)!;
    expect(orphan.order).toBeGreaterThan(c.id); // the result's id: the call is on the older page
    expect(orphan.row.step!.code.bytes).toBe(0);
    while (store.olderMore.value) await loadEarlier(store);
    expectComplete(store);
    const step = rowItems(store).find((i) => i.key === "s:" + c.call)!;
    expect(step.order).toBe(c.id);
    expect(step.row.step!.code.text).toBe("x");
    expect(step.row.step!.result_message_id).toBeGreaterThan(c.id);
  });

  test("an unresolved overlap inserts one gap row, and loading it closes the gap", async () => {
    daemon.chat(5);
    const store = await opened();
    const known = store.newest.value;
    daemon.chat(600);
    daemon.drain();
    transcriptEnvelope({ generation: generation.value, state: "connected" });
    await idle(store);
    let gaps = store.items.value.filter((i) => i.kind === "gap");
    expect(gaps.length).toBe(1);
    const gap = gaps[0] as GapItem;
    expect(gap.after).toBe(known);
    const keys = store.items.value.map((i) => i.key);
    expect(new Set(keys).size).toBe(keys.length);
    expect(store.items.value.map((i) => i.order)).toEqual(store.items.value.map((i) => i.order).sort((a, b) => a - b));
    // A second reconnect overlaps at once and adds no second gap.
    transcriptEnvelope({ generation: generation.value, state: "connected" });
    await idle(store);
    gaps = store.items.value.filter((i) => i.kind === "gap");
    expect(gaps.length).toBe(1);
    await loadGap(store, gaps[0] as GapItem);
    expectComplete(store);
  });

  test("previews disappear after the committed step; run.finished drops the rest after the final catch-up", async () => {
    daemon.chat(3);
    const store = await opened();
    const c = daemon.call("r1");
    sendAll(daemon.drain());
    send(daemon.event("tool.started", { run_id: "r1", call_id: c.call, tool_name: "python_repl" }));
    send(daemon.event("tool.started", { run_id: "r1", call_id: "call_lost", tool_name: "python_repl" }));
    await idle(store);
    send(daemon.event("tool.finished", { run_id: "r1", call_id: c.call, tool_name: "python_repl", status: "ok", duration_ms: 37 }));
    expect(store.previews.value.get(c.call!)).toMatchObject({ status: "ok", duration_ms: 37 });
    daemon.result(c.call!, "r1");
    sendAll(daemon.drain());
    await idle(store);
    expect(store.previews.value.has(c.call!)).toBe(false);
    expect(store.previews.value.has("call_lost")).toBe(true);
    expect(store.durations.value.get(c.call!)).toBe(37);
    daemon.runs.set("r1", { id: "r1", status: "completed" });
    send(daemon.event("run.finished", { run_id: "r1", status: "completed" }));
    expect(store.previews.value.has("call_lost")).toBe(true); // not before the final catch-up
    await idle(store);
    expect(store.previews.value.size).toBe(0);
    expect(store.runs.value.get("r1")?.status).toBe("completed");
  });

  test("run.finished of a failed run brings its reason, which no page repeats when the run added no message", async () => {
    daemon.chat(3);
    const store = await opened();
    send(daemon.event("run.started", { run_id: "r9", status: "running" }));
    send(daemon.event("run.finished", { run_id: "r9", status: "failed", failure: "model/sign-in", failed_model: "p/m" }));
    await idle(store);
    expect(store.runs.value.get("r9")).toMatchObject({ status: "failed", failure: "model/sign-in", failed_model: "p/m" });
  });

  test("events of another generation, profile or conversation do nothing", async () => {
    daemon.chat(3);
    const store = await opened();
    daemon.user();
    const [e] = daemon.drain();
    daemon.calls = [];
    transcriptEnvelope({ generation: generation.value - 1, event: e });
    send({ ...e, profile_id: "other" });
    send({ ...e, conversation_id: "c2" });
    await idle(store);
    expect(daemon.calls).toEqual([]);
    send(e);
    await idle(store);
    expectComplete(store);
  });

  test("a store of an earlier generation drops its late page", async () => {
    daemon.chat(3);
    const store = await opened();
    let release!: () => void;
    daemon.gate = new Promise((r) => (release = r));
    daemon.user();
    sendAll(daemon.drain());
    adopt(generation.value + 1);
    daemon.gate = null;
    release();
    await idle(store);
    expect(rowItems(store).length).toBe(expectedKeys(daemon).length - 1);
    expect(store.error.value).toBe("");
  });
});

describe("daemon fixtures", () => {
  const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

  test("snapshot, history, history_after and the event sequence merge into one item per message", async () => {
    const snapshot = fixture("snapshot") as TranscriptSnapshot;
    const history = fixture("history") as TranscriptPage;
    const after = fixture("history_after") as TranscriptPage;
    const events = fixture("events") as ApiEvent[];
    const afterCalls: number[] = [];
    api = {
      snapshot: async () => snapshot,
      before: async () => history,
      after: async (id) => {
        afterCalls.push(id);
        return id < (after.newest_id ?? 0) ? after : { conversation_id: snapshot.conversation.id, rows: [], has_more: false, runs: [] };
      },
    };
    const store = transcript("default", snapshot.conversation.id);
    await load(store);
    expect(store.olderMore.value).toBe(true);
    await loadEarlier(store);
    expect(store.olderMore.value).toBe(false);
    const envelope = (e: ApiEvent): Envelope => ({ generation: generation.value, profile_id: e.profile_id, event: e });
    for (const e of events) {
      if (e.kind === "resync") continue;
      transcriptEnvelope(envelope(e));
      await idle(store);
    }
    const keys = store.items.value.map((i) => i.key);
    const rows = [...history.rows, ...snapshot.rows, ...after.rows.filter((r) => r.step?.call_id !== "call_3")];
    expect(keys).toEqual(rows.map(keyOf));
    const call3 = rowItems(store).find((i) => i.key === "s:call_3")!;
    expect(call3.order).toBe(108);
    expect(call3.row.step).toMatchObject({ status: "ok", result_message_id: 109, value: { text: "23" } });
    expect(call3.row.step!.code.bytes).toBeGreaterThan(0); // the call's code survives the orphan result
    expect(store.previews.value.size).toBe(0);
    expect(store.durations.value.get("call_3")).toBe(37);
    expect(afterCalls[0]).toBe(108);
    // API-4 metadata is carried as is; legacy rows have none.
    const byId = new Map(rowItems(store).map((i) => [i.row.id, i.row]));
    expect(byId.get(90)!.source).toBeUndefined();
    expect(byId.get(90)!.run_id).toBeUndefined();
    expect(byId.get(94)!.source).toMatchObject({ kind: "job", job_kind: "heartbeat" });
    expect(byId.get(110)!.created_at).toBe("2026-11-26T10:00:30Z");
    expect(store.runs.value.get("a11ce000000000000000000000000010")?.status).toBe("completed");
    expect(store.runs.value.get("a11ce000000000000000000000000009")?.status).toBe("interrupted");
    expect(store.newest.value).toBe(110);
  });
});
