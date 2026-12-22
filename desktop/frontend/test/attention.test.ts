// The host says what is unseen; the page shows it, covers what it has shown and reports it.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { Attention, Conversation, SeenReport } from "../src/bridge/types";
import { showOutcomes } from "../src/shell/data";
import { closePanel, openPanel } from "../src/panel/state";
import { attentive, onScreen, pageVisible, panelMode, section, windowWidth } from "../src/shell/state";
import { attention, attentionRows, markShown, profileAttention, readFrom, reportSeen } from "../src/state/attention";
import { activeProfileId, connection, profileStore } from "../src/state/profile";

const conv = (id: string, attention: Attention = {}, over: Partial<Conversation> = {}): Conversation => ({ id, title: id, origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false, attention, ...over });
const reply = (message_id: number, action_seq = 0): Attention => ({ reply: { message_id, action_seq }, read_from: message_id - 1 });
const list = (profile: string, ...rows: Conversation[]) => (profileStore(profile).conversations.value = rows);

let gen = 500;
let reports: [string, string, SeenReport][];
let fail: unknown;
let stop: () => void;

beforeEach(() => {
  adopt(++gen);
  reports = [];
  fail = undefined;
  activeProfileId.value = "default";
  connection.value = "connected";
  attentive.value = true;
  onScreen.value = null;
  window.go = { main: { App: { Seen: async (p: string, c: string, r: SeenReport) => {
    reports.push([p, c, r]);
    if (fail) throw fail;
    return { generation: generation.value, profile_id: p, data: {} };
  } } } } as never;
  stop = reportSeen();
});
afterEach(() => {
  stop();
  vi.useRealTimers();
});

test("the list alone decides: replies, failures, reminders, nothing", () => {
  const reminders = [{ id: "r", text: "t", due_at: "", shown_at: "", revision: 1 }];
  list("default", conv("quiet"), conv("old host", {}, { attention: undefined }), conv("reply", reply(5)), conv("run", { ...reply(5), failed_run: "r1" }), conv("job", { failed_job: 2 }), conv("due", reply(5), { reminders }));
  expect(attentionRows("default").map((r) => [r.conversation.id, r.kind])).toEqual([["reply", "unread"], ["run", "failed"], ["job", "failed"], ["due", "reminder"]]);
  expect(attention("default", "a subagent")).toBeNull();
  expect(profileAttention("other")).toBe(0);
  expect(reports).toEqual([]);
});

test("a shown reply is covered at once and reported; a newer one is not", () => {
  markShown("default", "c", { message_id: 7 });
  expect(reports).toEqual([]); // nothing listed is unseen, so there is nothing to say
  list("default", conv("c", reply(7)));
  expect(attention("default", "c")).toBeNull();
  expect(reports).toEqual([["default", "c", { message_id: 7 }]]);
  list("default", conv("c", reply(9)));
  expect(attention("default", "c")).toBe("unread");
  expect(readFrom("default", profileStore("default").conversations.value[0])).toBe(8);
  markShown("default", "c", { message_id: 6 });
  expect(attention("default", "c")).toBe("unread");
  expect(reports).toHaveLength(1); // the same position is not sent again
  markShown("default", "c", { message_id: 9 });
  expect(attention("default", "c")).toBeNull();
  expect(reports.at(-1)).toEqual(["default", "c", { message_id: 9 }]);
});

test("the Resident's counters are independent, and profiles and connections apart", () => {
  list("default", conv("res", reply(20, 5)));
  list("other", conv("res", reply(20, 5)));
  markShown("default", "res", { message_id: 20, action_seq: 4 });
  expect(attention("default", "res")).toBe("unread");
  markShown("default", "res", { message_id: 0, action_seq: 5 });
  expect(attention("default", "res")).toBeNull();
  expect(attention("other", "res")).toBe("unread");
  expect(reports.at(-1)).toEqual(["default", "res", { message_id: 20, action_seq: 5 }]);
  adopt(++gen); // another home may use the same ids
  list("default", conv("res", reply(20, 5)));
  expect(attention("default", "res")).toBe("unread");
});

test("what was shown offline is reported after the reconnect, against the new list", () => {
  list("default", conv("c", reply(7)));
  connection.value = "reconnecting";
  markShown("default", "c", { message_id: 7 });
  expect([attention("default", "c"), reports]).toEqual([null, []]);
  list("default", conv("c", reply(9)));
  expect(reports).toEqual([]);
  connection.value = "connected";
  expect(reports[0]).toEqual(["default", "c", { message_id: 7 }]);
  expect(attention("default", "c")).toBe("unread");
});

test("a report that failed on the way is repeated; a refused one is not", async () => {
  vi.useFakeTimers();
  fail = JSON.stringify({ code: "unavailable", message: "gone", retryable: true });
  list("default", conv("c", reply(7)));
  markShown("default", "c", { message_id: 7 });
  await vi.advanceTimersByTimeAsync(10);
  fail = JSON.stringify({ code: "internal", message: "disk", retryable: false });
  await vi.advanceTimersByTimeAsync(3100);
  expect(reports).toHaveLength(2);
  fail = JSON.stringify({ code: "not_found", message: "deleted", retryable: false });
  await vi.advanceTimersByTimeAsync(10_000);
  expect(reports).toHaveLength(3);
});

test("the page of a conversation shows how its run ended, only while the owner can look at it", () => {
  const off = showOutcomes();
  onScreen.value = { profileId: "default", conversationId: "front" };
  attentive.value = false;
  list("default", conv("front", { failed_run: "r1", failed_job: 3, ...reply(5) }), conv("behind", { failed_run: "b1" }));
  expect(attention("default", "front")).toBe("failed");
  attentive.value = true;
  // The reply waits for its rows to render.
  expect(attention("default", "front")).toBe("unread");
  expect(attention("default", "behind")).toBe("failed");
  expect(reports).toEqual([["default", "front", { run_id: "r1", failed_job: 3 }]]);
  // A subagent of it is on screen, or another page: the row stays selected, its page is not up.
  profileStore("default").selected.value = "front";
  onScreen.value = { profileId: "default", conversationId: "child" };
  list("default", conv("front", { failed_run: "r2" }));
  expect(attention("default", "front")).toBe("failed");
  off();
});

test("a side panel over the page hides it until the panel closes; a docked one does not", () => {
  const off = showOutcomes();
  const width = windowWidth.value;
  section.value = "conversations";
  onScreen.value = { profileId: "default", conversationId: "c" };
  let job = 3;
  for (const kind of ["details", "board"] as const) {
    for (const covered of [390, 768]) {
      windowWidth.value = covered;
      openPanel({ kind, conversationId: "c" });
      list("default", conv("c", { failed_job: ++job }));
      expect([kind, covered, panelMode.value, pageVisible.value, attention("default", "c")]).toEqual([kind, covered, "overlay", false, "failed"]);
      closePanel();
      expect(attention("default", "c")).toBeNull();
    }
  }
  windowWidth.value = 1800;
  openPanel({ kind: "details", conversationId: "c" });
  list("default", conv("c", { failed_job: ++job }));
  expect([panelMode.value, pageVisible.value, attention("default", "c")]).toEqual(["docked", true, null]);
  closePanel();
  windowWidth.value = width;
  off();
});

test("attention rows are newest first", () => {
  const at = (id: string, iso: string, a?: Attention) => conv(id, a, { last_activity_at: iso });
  list("other", at("old", "2026-12-18T10:00:00Z", reply(1)), at("new", "2026-12-18T12:00:00Z", { failed_run: "x" }), at("quiet", "2026-12-18T13:00:00Z"));
  expect(attentionRows("other").map((r) => r.conversation.id)).toEqual(["new", "old"]);
});
