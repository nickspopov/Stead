// The active profile's attention count covers listed conversations only (61 \"need you\" from subagent conversations).
import { beforeEach, expect, test } from "vitest";
import type { ApiEvent, Conversation } from "../src/bridge/types";
import { attention, attentionState, ingest, observe, profileAttention } from "../src/state/attention";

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
