// The active profile's attention count covers listed conversations only (61 \"need you\" from subagent conversations).
import { beforeEach, expect, test } from "vitest";
import type { ApiEvent, Conversation } from "../src/bridge/types";
import { attention, attentionRows, attentionState, ingest, observe, profileAttention, seen, seenResident } from "../src/state/attention";
import { profileStore } from "../src/state/profile";

const conv = (id: string): Conversation => ({ id, title: id, origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false }) as Conversation;
const ev = (conversation_id: string, kind: string, payload: Record<string, unknown>): ApiEvent => ({ profile_id: "default", conversation_id, kind, payload }) as unknown as ApiEvent;

beforeEach(() => {
  localStorage.clear();
  attentionState.value = {};
  for (const id of ["default", "a", "b", "other"]) profileStore(id).conversations.value = [];
});

/** listed loads a profile's conversation list as the shell does: the store, then observe. */
const listed = (profileId: string, conversations: Conversation[]) => {
  profileStore(profileId).conversations.value = conversations;
  observe(profileId, conversations);
};

test("events of a subagent conversation do not count as needing the owner", () => {
  listed("default", [conv("root")]);
  ingest(ev("child", "run.started", { run_id: "r1" }), null);
  ingest(ev("child", "message.appended", { id: 5 }), null);
  ingest(ev("child", "run.finished", { run_id: "r1", status: "failed" }), null);
  expect(attention("default", "child")).toBe("failed");
  expect(profileAttention("default")).toBe(0);
});

test("a listed conversation still needs you after a run finished while away", () => {
  listed("default", [conv("root")]);
  // The app was closed: the next list shows a newer ended run.
  listed("default", [{ ...conv("root"), last_run: { id: "r2", status: "completed" } } as Conversation]);
  expect(attention("default", "root")).toBe("finished");
  expect(profileAttention("default")).toBe(1);
});

test("stale stored entries outside the list are not counted", () => {
  profileStore("default").conversations.value = [conv("root")];
  attentionState.value = { default: { old: { seen: { messageId: 0, runId: "" }, known: { messageId: 9, runId: "x", status: "completed" }, quiet: "", marks: [] } } };
  expect(profileAttention("default")).toBe(0);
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
  profileStore("default").conversations.value = [resident("res")];
  expect(profileAttention("default")).toBe(0);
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
  seen("default", "res", 13, { id: "r", status: "completed" });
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
  seen("default", "res", 0, { id: "h2", status: "completed" });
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

test("an ordinary conversation is unread only when a run answered in its local chat", () => {
  observe("default", [conv("root"), resident("res")]);
  // Tool output, a child result and a run that answered elsewhere (Slack, a child route, an empty final) are not replies.
  ingest(ev("root", "run.started", { run_id: "r1" }), null);
  ingest(ev("root", "message.appended", { id: 3 }), null);
  ingest(ev("root", "child.changed", { child_id: "k", status: "completed" }), null);
  ingest(ev("root", "run.finished", { run_id: "r1", status: "completed" }), null);
  expect(attention("default", "root")).toBeNull();
  ingest(ev("root", "run.started", { run_id: "r2" }), null);
  ingest(ev("root", "run.finished", { run_id: "r2", status: "completed", notice: "reply" }), null);
  expect(attention("default", "root")).toBe("unread");
  seen("default", "root", 0, { id: "r2", status: "completed" });
  expect(attention("default", "root")).toBeNull();
  expect(attention("default", "res")).toBeNull();
});

test("seeing a run start is not seeing its outcome; a run first seen running is not history", () => {
  listed("default", [conv("watched"), { ...conv("running"), last_run: { id: "q1", status: "running" } } as Conversation]);
  const front = { profileId: "default", conversationId: "watched" };
  ingest(ev("watched", "run.started", { run_id: "w1" }), front);
  seen("default", "watched", 0, { id: "w1", status: "running" });
  // The owner leaves before the end; the same run fails.
  ingest(ev("watched", "run.finished", { run_id: "w1", status: "failed", notice: "failed" }), null);
  expect(attention("default", "watched")).toBe("failed");
  // A stale list that still shows the run going does not take the failure back.
  listed("default", [{ ...conv("watched"), last_run: { id: "w1", status: "running" } } as Conversation, { ...conv("running"), last_run: { id: "q1", status: "running" } } as Conversation]);
  expect(attention("default", "watched")).toBe("failed");

  ingest(ev("running", "run.finished", { run_id: "q1", status: "failed" }), null);
  expect(attention("default", "running")).toBe("failed");
});

test("seeing a conversation clears a failed run; a failure watched live never lights", () => {
  listed("default", [conv("root"), conv("live")]);
  ingest(ev("root", "run.started", { run_id: "r1" }), null);
  ingest(ev("root", "run.finished", { run_id: "r1", status: "failed" }), null);
  expect(attention("default", "root")).toBe("failed");
  seen("default", "root", 0, { id: "r1", status: "failed" });
  expect(attention("default", "root")).toBeNull();
  // The list read after it still reports the failed run; it stays seen.
  listed("default", [{ ...conv("root"), last_run: { id: "r1", status: "failed" } } as Conversation, conv("live")]);
  expect(attention("default", "root")).toBeNull();
  // A newer failed run lights again.
  ingest(ev("root", "run.started", { run_id: "r2" }), null);
  ingest(ev("root", "run.finished", { run_id: "r2", status: "interrupted" }), null);
  expect(attention("default", "root")).toBe("failed");

  const front = { profileId: "default", conversationId: "live" };
  ingest(ev("live", "run.started", { run_id: "l1" }), front);
  ingest(ev("live", "run.finished", { run_id: "l1", status: "failed" }), front);
  expect(attention("default", "live")).toBeNull();
});

test("another agent counts only its listed conversations; without a list it counts none", () => {
  for (let i = 0; i < 103; i++) {
    ingest(evIn("other", `child${i}`, "run.started", { run_id: `c${i}` }), null);
    ingest(evIn("other", `child${i}`, "run.finished", { run_id: `c${i}`, status: "completed" }), null);
  }
  ingest(evIn("other", "o1", "run.finished", { run_id: "o", status: "completed", notice: "reply" }), null);
  expect(profileAttention("other")).toBe(0);
  listed("other", [conv("o1"), conv("o2")]);
  expect(attentionRows("other").map((r) => [r.conversation.id, r.kind])).toEqual([["o1", "unread"]]);
  expect(profileAttention("default")).toBe(0);
});

test("a reply to a profile never opened before its list loads is not lost", () => {
  ingest(evIn("other", "new", "run.started", { run_id: "n1" }), null);
  ingest(evIn("other", "new", "message.appended", { id: 7 }), null);
  ingest(evIn("other", "new", "run.finished", { run_id: "n1", status: "completed", notice: "reply" }), null);
  listed("other", [{ ...conv("new"), last_run: { id: "n1", status: "completed" } } as Conversation]);
  expect(attention("other", "new")).toBe("unread");
  expect(profileAttention("other")).toBe(1);
});

test("attention rows are newest first", () => {
  const at = (id: string, iso: string) => ({ ...conv(id), last_activity_at: iso }) as Conversation;
  listed("other", [at("old", "2026-12-18T10:00:00Z"), at("new", "2026-12-18T12:00:00Z"), at("quiet", "2026-12-18T13:00:00Z")]);
  ingest(evIn("other", "old", "run.finished", { run_id: "x1", status: "completed", notice: "reply" }), null);
  ingest(evIn("other", "new", "run.finished", { run_id: "x2", status: "failed" }), null);
  expect(attentionRows("other").map((r) => r.conversation.id)).toEqual(["new", "old"]);
});
