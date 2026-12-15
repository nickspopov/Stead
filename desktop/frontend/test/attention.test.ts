// The active profile's attention count covers listed conversations only (61 \"need you\" from subagent conversations).
import { beforeEach, expect, test } from "vitest";
import type { ApiEvent, Conversation } from "../src/bridge/types";
import { attention, attentionState, ingest, observe, profileAttention, seen, seenResident } from "../src/state/attention";

const conv = (id: string): Conversation => ({ id, title: id, origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false }) as Conversation;
const ev = (conversation_id: string, kind: string, payload: Record<string, unknown>): ApiEvent => ({ profile_id: "default", conversation_id, kind, payload }) as unknown as ApiEvent;

beforeEach(() => {
  localStorage.clear();
  attentionState.value = {};
});

test("events of a subagent conversation do not count as needing the owner", () => {
  observe("default", [conv("root")]);
  ingest(ev("child", "run.started", { run_id: "r1" }), null);
  ingest(ev("child", "message.appended", { id: 5 }), null);
  ingest(ev("child", "run.finished", { run_id: "r1", status: "completed" }), null);
  expect(attention("default", "child")).toBe("finished");
  expect(profileAttention("default", ["root"]).total).toBe(0);
});

test("a listed conversation still needs you after a run finished while away", () => {
  observe("default", [conv("root")]);
  ingest(ev("root", "run.started", { run_id: "r2" }), null);
  ingest(ev("root", "run.finished", { run_id: "r2", status: "completed" }), null);
  expect(attention("default", "root")).toBe("finished");
  expect(profileAttention("default", ["root"]).total).toBe(1);
});

test("stale stored entries outside the list are not counted", () => {
  attentionState.value = { default: { old: { seen: { messageId: 0, runId: "" }, known: { messageId: 9, runId: "x", status: "completed" }, quiet: "", marks: [] } } };
  expect(profileAttention("default", ["root"]).total).toBe(0);
});

const resident = (id: string, message_id = 0, action_seq = 0, last_run?: { id: string; status: string }): Conversation =>
  ({ ...conv(id), last_run, resident: { mode: "on", epoch: 1, local_reply: { message_id, action_seq } } }) as unknown as Conversation;
const evIn = (profile_id: string, conversation_id: string, kind: string, payload: Record<string, unknown>): ApiEvent =>
  ({ profile_id, conversation_id, kind, payload }) as unknown as ApiEvent;
const heartbeat = (id: string, run: string, firstMessage: number) => {
  ingest(ev(id, "run.started", { run_id: run }), null);
  ingest(ev(id, "message.appended", { id: firstMessage }), null);
  ingest(ev(id, "message.appended", { id: firstMessage + 1 }), null);
  ingest(ev(id, "child.changed", { child_id: `c-${run}`, status: "completed" }), null);
  ingest(ev(id, "job.occurred", { job_id: "j", occurrence_id: `o-${run}`, status: "completed" }), null);
  ingest(ev(id, "run.finished", { run_id: run, status: "completed" }), null);
};
const localReply = (id: string, message_id?: number, action_seq?: number) =>
  ingest(ev(id, "resident.reply", { run_id: "r", kind: action_seq ? "message" : "final", audience: "local", message_id, action_seq }), null);

test("the initial list does not light past Resident replies", () => {
  observe("default", [resident("res", 40, 3, { id: "r0", status: "completed" })]);
  expect(attention("default", "res")).toBeNull();
});

test("three quiet heartbeats and a manual unsent final raise nothing", () => {
  observe("default", [resident("res", 40, 3)]);
  heartbeat("res", "h1", 41);
  heartbeat("res", "h2", 43);
  heartbeat("res", "h3", 45);
  expect(attention("default", "res")).toBeNull();
  observe("default", [resident("res", 40, 3, { id: "h3", status: "completed" })]);
  expect(attention("default", "res")).toBeNull();
  expect(profileAttention("default", ["res"]).total).toBe(0);
});

test("a Slack reply raises nothing; an explicit local reply raises unread until the chat renders it", () => {
  observe("default", [resident("res")]);
  ingest(ev("res", "resident.reply", { run_id: "r", kind: "message", audience: "slack", action_seq: 1, target_message_id: 7 }), null);
  expect(attention("default", "res")).toBeNull();
  localReply("res", 12, 2);
  expect(attention("default", "res")).toBe("unread");
  // Raw activity, even in the foreground, does not clear it.
  const front = { profileId: "default", conversationId: "res" };
  ingest(ev("res", "message.appended", { id: 13 }), front);
  seen("default", "res", 13, "r");
  expect(attention("default", "res")).toBe("unread");
  seenResident("default", "res", { message_id: 12, action_seq: 2 });
  expect(attention("default", "res")).toBeNull();
});

test("watermarks are component-wise and tolerate out-of-order replies", () => {
  observe("default", [resident("res")]);
  localReply("res", 20);
  localReply("res", undefined, 5);
  localReply("res", undefined, 4);
  seenResident("default", "res", { message_id: 20, action_seq: 4 });
  expect(attention("default", "res")).toBe("unread");
  seenResident("default", "res", { message_id: 0, action_seq: 5 });
  expect(attention("default", "res")).toBeNull();
  localReply("res", 18);
  expect(attention("default", "res")).toBeNull();
});

test("a reply that arrived before the list is still unread; run events before it are not", () => {
  ingest(ev("res", "run.started", { run_id: "h1" }), null);
  ingest(ev("res", "run.finished", { run_id: "h1", status: "completed" }), null);
  localReply("res", 30);
  observe("default", [resident("res", 30, 2, { id: "h1", status: "completed" })]);
  expect(attention("default", "res")).toBe("unread");
  seenResident("default", "res", { message_id: 30, action_seq: 0 });
  expect(attention("default", "res")).toBeNull();
});

test("a reconnect list with a newer local reply raises unread", () => {
  observe("default", [resident("res", 10, 1)]);
  observe("default", [resident("res", 10, 2)]);
  expect(attention("default", "res")).toBe("unread");
});

test("failures stay separate: a failed run or job is failed, not unread", () => {
  observe("default", [resident("res")]);
  ingest(ev("res", "run.started", { run_id: "h1" }), null);
  ingest(ev("res", "run.finished", { run_id: "h1", status: "failed" }), null);
  expect(attention("default", "res")).toBe("failed");
  ingest(ev("res", "run.started", { run_id: "h2" }), null);
  ingest(ev("res", "run.finished", { run_id: "h2", status: "completed" }), null);
  expect(attention("default", "res")).toBeNull();
  ingest(ev("res", "job.occurred", { job_id: "j", occurrence_id: "o1", status: "failed" }), null);
  expect(attention("default", "res")).toBe("failed");
  seen("default", "res", 0, "h2");
  expect(attention("default", "res")).toBeNull();
});

test("Resident watermarks are per profile", () => {
  observe("a", [resident("res")]);
  observe("b", [resident("res")]);
  ingest(evIn("a", "res", "resident.reply", { run_id: "r", kind: "final", audience: "local", message_id: 9 }), null);
  expect(attention("a", "res")).toBe("unread");
  expect(attention("b", "res")).toBeNull();
  seenResident("b", "res", { message_id: 9, action_seq: 0 });
  expect(attention("a", "res")).toBe("unread");
});

test("an ordinary conversation keeps unread and finished", () => {
  observe("default", [conv("root"), resident("res")]);
  ingest(ev("root", "message.appended", { id: 3 }), null);
  expect(attention("default", "root")).toBe("unread");
  ingest(ev("root", "run.started", { run_id: "r1" }), null);
  ingest(ev("root", "run.finished", { run_id: "r1", status: "completed" }), null);
  expect(attention("default", "root")).toBe("finished");
  expect(attention("default", "res")).toBeNull();
});
