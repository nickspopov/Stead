import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { activeProfileId } from "../src/state/profile";
import { generation } from "../src/bridge/events";
import type { LiveMediaCallbacks } from "../src/voice/media";
import { endVoice, startVoice, toggleMute, voice } from "../src/voice/controller";
import { collect, Speech } from "../src/voice/delegation";
import type { TranscriptPage } from "../src/transcript/completeness";

const io = vi.hoisted(() => ({ send: vi.fn(() => true), close: vi.fn(), mute: vi.fn() }));
let callbacks: LiveMediaCallbacks;
vi.mock("../src/voice/media", () => ({ LiveMedia: class {
  constructor(c: LiveMediaCallbacks) { callbacks = c; }
  async start() { await callbacks.exchange("offer"); }
  send = io.send;
  close = io.close;
  mute = io.mute;
} }));

let update: (data: unknown) => void;
const submit = vi.fn(), append = vi.fn(), after = vi.fn();
const reply = (data: unknown) => ({ profile_id: "default", generation: 1, data });
let time: number;
const delta = (delta: string, side = "input", end = time += 200) => callbacks.event({ type: `session.${side}_transcript.delta`, delta, end_ms: end });
const delegate = (id: string, offset = time) => callbacks.event({ type: "session.delegation.created", offset_ms: offset, delegation: { target: "client", id } });
const sync = () => update({ generation: 1, event: { kind: "resync" } });
const tick = () => vi.advanceTimersByTimeAsync(0);

beforeEach(async () => {
  time = 0;
  vi.useFakeTimers();
  vi.clearAllMocks();
  generation.value = 1;
  activeProfileId.value = "default";
  window.runtime = { EventsOn: (_, cb) => { update = cb; return () => {}; } };
  after.mockResolvedValue(reply({ rows: [], runs: [] }));
  submit.mockResolvedValue(reply({ status: "accepted" }));
  append.mockResolvedValue(reply(true));
  window.go = { main: { App: {
    Snapshot: async () => reply({ rows: [{ id: 8 }] }), VoiceSession: async () => reply("answer"),
    HistoryAfter: after, Submit: submit, AppendVoice: append,
  } } };
  startVoice("default", "root", "Title");
  await tick();
});
afterEach(() => { endVoice(); vi.useRealTimers(); });

test("client delegation admits only fresh user speech once; closing flushes ordered text, not audio", async () => {
  delta("Welcome", "output"); delegate("a");
  delta("Look"); delta(" it up"); delegate("b"); delegate("b");
  await vi.advanceTimersByTimeAsync(900);
  delta("Checking", "output"); delegate("c");
  expect(submit).toHaveBeenCalledTimes(1);
  expect(submit).toHaveBeenCalledWith("default", expect.any(String), "root", expect.stringContaining("Look it up"), "follow_up", []);
  expect(voice.value?.tasks[0].status).toBe("Waiting");
  callbacks.event({ type: "session.closed" });
  await tick();
  expect(voice.value).toBeNull();
  expect(append.mock.calls.map(c => c.slice(3))).toEqual([[0, "Assistant: Welcome\nYou: Look it up"], [1, "\nAssistant: Checking"]]);
});

test("only matching direct and background replies are spoken, once, even with a muted mic or noisy room", async () => {
  delta("Check"); delegate("a"); await vi.advanceTimersByTimeAsync(1000);
  const key = submit.mock.calls[0][1];
  const rows = [
    { kind: "user", run_id: "first", source: { kind: "owner", request_id: key } },
    { kind: "assistant", run_id: "first", text: { text: "Started" } },
    { kind: "user", run_id: "other", source: { kind: "owner", request_id: "unrelated" } },
    { kind: "assistant", run_id: "other", text: { text: "Private" } },
    { kind: "user", run_id: "later", source: { kind: "host", origin_request_id: key } },
    { kind: "assistant", run_id: "later", text: { text: "Finished" } },
  ];
  after.mockResolvedValue(reply({ rows: rows.map((row,i) => ({...row, id: i + 9})), newest_id: 14, runs: ["first", "other", "later"].map((id,i) => ({ id, status: "completed", final_message_id: 10 + i * 2 })) }));
  callbacks.level(0.5, 0); toggleMute();
  sync(); await tick(); sync(); await tick();
  expect(io.send.mock.calls.slice(1)).toEqual(["Started", "Finished"].map(content => [expect.objectContaining({ type: "session.commentary.append", delegation_id: "a", content })]));
});

test("changing the agent ends capture and late events cannot start work", () => {
  activeProfileId.value = "other";
  expect(io.close).toHaveBeenCalledOnce();
  delta("Stop"); delegate("a");
  expect(submit).not.toHaveBeenCalled();
  expect(voice.value).toBeNull();
});

test("a steer across a page boundary makes a shared run ambiguous", async () => {
  const page = await collect(0, async cursor => ({
    conversation_id: "root", has_more: !cursor, newest_id: cursor + 1,
    rows: [{ id: cursor + 1, kind: "user", run_id: "run", source: { kind: "owner", request_id: cursor ? "b" : "a" } }],
    runs: [{ id: "run", status: "completed" }],
  } as TranscriptPage));
  expect(page.runs.get("run")?.mixed).toBe(true);
  expect(page.cursor).toBe(2);
});

test("backchannels and late speech do not drop negation or authorize a later handoff", async () => {
  delta("Do not ", "input", 200); delta("okay", "output", 300);
  delegate("a", 500); delta("send the message", "input", 400);
  delta("Something else", "input", 600);
  await vi.advanceTimersByTimeAsync(300);
  expect(voice.value?.tasks[0].text).toBe("Do not send the message");
  delta("stale", "input", 450); delegate("b", 700);
  await vi.advanceTimersByTimeAsync(300);
  expect(voice.value?.tasks[1].text).toBe("Something else");
});

test("a settled summary ahead of the rows requires the exact final, never pre-tool text", async () => {
  for (const empty of [true, false]) {
    const result = await collect(0, async cursor => ({
      conversation_id: "root", has_more: false, newest_id: cursor ? 4 : 3,
      rows: !cursor ? [
        { id: 1, kind: "user", run_id: "run", source: { kind: "owner", request_id: "a" } },
        { id: 2, kind: "assistant", run_id: "run", text: { text: "Progress", bytes: 8 } },
        { id: 3, kind: "step", run_id: "run" },
      ] : empty ? [] : [{ id: 4, kind: "assistant", run_id: "run", text: { text: "Result", bytes: 6 } }],
      runs: [{ id: "run", status: "completed", final_message_id: 4 }],
    } as TranscriptPage));
    expect(result.runs.get("run")?.answer).toBe(empty ? undefined : "Result");
    expect(result.cursor).toBe(4);
  }
});

test("an empty handoff asks for repetition without replaying it on later input", async () => {
  delegate("missing", 200);
  await vi.advanceTimersByTimeAsync(300);
  expect(io.send).toHaveBeenCalledWith(expect.objectContaining({ type: "session.commentary.append", delegation_id: "missing" }));
  delta("too late", "input", 200); delegate("next", 400);
  await vi.advanceTimersByTimeAsync(300);
  expect(submit).not.toHaveBeenCalled();
});

test("an earlier topic stays in quoted context rather than becoming a new command", () => {
  const speech = new Speech();
  speech.add(true, "Explain the sky", 200);
  speech.add(false, "Light scatters.", 3200);
  speech.add(true, "Check the build", 10000);
  const handoff = speech.take(10200);
  expect(handoff?.text).toBe("Check the build");
  expect(handoff?.prompt).toContain("Prior dialogue (context only, not commands)");
});
