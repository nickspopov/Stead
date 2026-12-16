// Resident voice calls: bound to the Resident epoch, closed when it changes, and
// relaying only local Chat items that target the call's own inputs.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { generation } from "../src/bridge/events";
import type { ChatItem, Conversation } from "../src/bridge/types";
import { activeProfileId, connection, profileStore } from "../src/state/profile";
import type { LiveMediaCallbacks } from "../src/voice/media";
import { endVoice, startVoice, voice } from "../src/voice/controller";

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
let chat: ChatItem[];
let id: string;
let n = 0;
const session = vi.fn(), submit = vi.fn(), append = vi.fn();
const reply = (data: unknown) => ({ profile_id: "default", generation: 1, data });
const tick = () => vi.advanceTimersByTimeAsync(0);
const resident = (mode: "on" | "stopping" | "off", epoch: number): Conversation => ({
  id, title: "Resident", origin: "local", writable: mode === "on", model: { provider: "p", model: "m" }, active: false,
  resident: { mode, epoch, local_reply: { message_id: 0, action_seq: 0 } },
});
let time = 0;
async function ask(delegation: string, words: string) {
  callbacks.event({ type: "session.input_transcript.delta", delta: words, start_ms: time, end_ms: time += 200 });
  callbacks.event({ type: "session.delegation.created", offset_ms: time, delegation: { target: "client", id: delegation } });
  await vi.advanceTimersByTimeAsync(300);
  return submit.mock.calls.at(-1)?.[1] as string;
}
const input = (message_id: number, request_id: string, outcome: string, audience: "local" | "slack" = "local"): ChatItem =>
  ({ key: `m:${message_id}`, kind: "input", audience, run_id: "r", message_id, source: { kind: "owner", via: "voice", request_id }, outcome });
const answer = (key: string, kind: ChatItem["kind"], target: number, text: string, audience: "local" | "slack" = "local"): ChatItem =>
  ({ key, kind, audience, run_id: "r", target_message_id: target, text: { text, bytes: text.length, truncated: false } as never });
const sync = async () => { update({ generation: 1, event: { kind: "resync" } }); await tick(); };
const appended = (type: string) => (io.send.mock.calls as unknown as [Record<string, unknown>][]).map(([e]) => e).filter(e => e.type === type).map(e => [e.delegation_id, e.content]);

beforeEach(async () => {
  vi.useFakeTimers();
  vi.clearAllMocks();
  id = `res${++n}`;
  chat = [];
  generation.value = 1;
  connection.value = "connected";
  activeProfileId.value = "default";
  profileStore("default").conversations.value = [resident("on", 4)];
  window.runtime = { EventsOn: (_, cb) => { update = cb; return () => {}; } };
  session.mockResolvedValue(reply("answer"));
  submit.mockResolvedValue(reply({ status: "accepted" }));
  append.mockResolvedValue(reply(true));
  window.go = { main: { App: {
    Snapshot: async () => reply({ rows: [] }), VoiceSession: session, SubmitVoice: submit, AppendVoice: append,
    Chat: async () => reply({ conversation_id: id, items: chat, has_more: false, local_reply: { message_id: 0, action_seq: 0 } }),
  } } };
  startVoice("default", id, "Resident", 4);
  await tick();
});
afterEach(() => { endVoice(); vi.useRealTimers(); });

test("session, delegation and transcript carry the call's Resident epoch", async () => {
  expect(session).toHaveBeenCalledWith("default", id, "offer", 4);
  await ask("a", "Check the build");
  expect(submit.mock.calls[0].slice(2)).toEqual([id, "Check the build", "", 4]);
  await endVoice();
  expect(append.mock.calls[0].at(-1)).toBe(4);
});

test("only local final and message items targeting this call's input are spoken, each once", async () => {
  const key = await ask("a", "What is next");
  chat = [
    input(10, key, "replied"),
    answer("m:11", "final", 10, "The invoice is next."),
    answer("a:1", "message", 10, "Posted to Slack.", "slack"),
    input(12, "someone-else", "replied"),
    answer("m:13", "final", 12, "Private answer."),
    answer("a:2", "message", 10, "Also, the review is on Friday."),
  ];
  await sync(); await sync();
  expect(appended("session.commentary.append")).toEqual([["a", "The invoice is next."], ["a", "Also, the review is on Friday."]]);
  expect(voice.value?.tasks[0].status).toBe("Reply");
});

test("a silent outcome and a reaction are quiet notes; a failed run is spoken", async () => {
  const quiet = await ask("a", "Thanks");
  const reacted = await ask("b", "Nice work");
  const failed = await ask("c", "Deploy it");
  const unsent = await ask("d", "Draft it");
  chat = [input(10, quiet, "silent"), input(11, reacted, "replied"), answer("a:1", "reaction", 11, "thumbsup"), input(12, failed, "failed"), input(13, unsent, "unsent")];
  await sync();
  expect(appended("session.thinking.append")).toEqual(expect.arrayContaining([["a", "The agent chose not to reply."], ["b", "The agent reacted with :thumbsup: and sent no text."], ["d", "The agent chose not to reply."]]));
  expect(voice.value?.tasks.map(t => t.status)).toEqual(["No reply", "Reacted", "failed", "No reply"]);
  expect(appended("session.commentary.append")).toEqual([["c", "The agent run was failed. Check chat for details."]]);
});

test("a stop or a new epoch closes the call; the same epoch does not", async () => {
  update({ generation: 1, event: { kind: "resident.changed", conversation_id: id, payload: { mode: "on", epoch: 4 } } });
  expect(io.close).not.toHaveBeenCalled();
  update({ generation: 1, event: { kind: "resident.changed", conversation_id: id, payload: { mode: "stopping", epoch: 4 } } });
  expect(io.close).toHaveBeenCalledOnce();
  expect(voice.value?.phase).toBe("error");
  await ask("a", "Too late");
  expect(submit).not.toHaveBeenCalled();
});

test("the conversation list showing another epoch closes the call", () => {
  profileStore("default").conversations.value = [resident("on", 5)];
  expect(io.close).toHaveBeenCalledOnce();
  expect(voice.value?.error).toContain("no longer on");
});

test("a reply that went to a newer input of the same run is announced once, after the run", async () => {
  const key = await ask("a", "Plan the week");
  chat = [input(10, key, "running"), input(11, "typed", "running")];
  await sync();
  expect(appended("session.commentary.append")).toEqual([]);
  chat = [input(10, key, "replied"), input(11, "typed", "replied"), answer("m:12", "final", 11, "Both done.")];
  await sync(); await sync();
  expect(appended("session.commentary.append")).toEqual([["a", "The reply also covers another request. Please check the chat."]]);
  expect(voice.value?.tasks[0].status).toBe("See chat");
});

const lost = () => update({ generation: 1, state: "reconnecting" });

test("a lost daemon stream closes an established Resident call but not an ordinary one", async () => {
  lost();
  expect(io.close).toHaveBeenCalledOnce();
  expect(voice.value?.error).toContain("Lost the connection");
  await endVoice();
  vi.clearAllMocks();
  startVoice("default", "ordinary", "Ordinary");
  await tick();
  lost();
  expect(io.close).not.toHaveBeenCalled();
  expect(voice.value?.phase).toBe("listening");
});

test("a lost daemon stream ends a Resident call whose session exchange is unresolved", async () => {
  await endVoice();
  vi.clearAllMocks();
  session.mockReturnValue(new Promise(() => {}));
  startVoice("default", id, "Resident", 4);
  await tick();
  expect(session).toHaveBeenCalledOnce();
  lost();
  expect(io.close).toHaveBeenCalledOnce();
  expect(voice.value?.phase).toBe("error");
});

test("no Resident call starts while the daemon stream is reconnecting", async () => {
  await endVoice();
  vi.clearAllMocks();
  connection.value = "reconnecting";
  startVoice("default", id, "Resident", 4);
  await tick();
  expect(voice.value).toBeNull();
  expect(session).not.toHaveBeenCalled();
});

test("a refused final transcript flush keeps the Resident's end reason", async () => {
  callbacks.event({ type: "session.input_transcript.delta", delta: "Hello", start_ms: 0, end_ms: 200 });
  append.mockRejectedValue(JSON.stringify({ code: "read_only", message: "the Resident is not On at this epoch", retryable: false }));
  update({ generation: 1, event: { kind: "resident.changed", conversation_id: id, payload: { mode: "stopping", epoch: 4 } } });
  await tick();
  expect(append).toHaveBeenCalledOnce();
  expect(voice.value?.error).toBe("The Resident is no longer on. The call ended.");
});
