import { render } from "preact";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";

const calls: [string, unknown[]][] = [];
vi.mock("../src/bridge/wails", async (original) => ({
  ...(await original<typeof import("../src/bridge/wails")>()),
  requestID: () => "req",
  ReminderDone: async (...args: unknown[]) => (calls.push(["done", args]), { status: "settled" }),
  ReminderSnooze: async (...args: unknown[]) => {
    calls.push(["snooze", args]);
    throw { code: "conflict", message: "the reminder was already answered or withdrawn", retryable: false };
  },
  ReminderKickOff: async (...args: unknown[]) => {
    calls.push(["kick", args]);
    await new Promise((done) => setTimeout(done, 60));
    return { status: "accepted" };
  },
  Conversations: async () => ({ conversations: listed }),
}));

const { HiddenReminders, ReminderCard } = await import("../src/reminders");
const { hiddenReminders, interleave, onScreen, revealNext, visibleCards, watchCard } = await import("../src/reminders/feed");
const { configureTranscriptAPI, transcript } = await import("../src/state/transcript");
configureTranscriptAPI(() => ({}) as never);
const { inOneHour, localInput, parseInput, tomorrowMorning, when } = await import("../src/reminders/when");
const { groupConversations } = await import("../src/shell/sidebar");
const { announcement, home } = { ...(await import("../src/shell/state")), ...(await import("../src/state/profile")) };
const { attention, attentionState, ingest, observe, seen, unseen } = await import("../src/state/attention");
const { reading, readingKey } = await import("../src/transcript/reading");
const { togglePin } = await import("../src/state/pins");
const { activeProfileId, connection, profileStore } = await import("../src/state/profile");

const now = Date.parse("2026-12-21T12:00:00Z");
const model = { provider: "p", model: "m" };
const conv = (id: string, over: Partial<Conversation> = {}): Conversation => ({ id, name: id, title: id, origin: "local", writable: true, active: false, model, last_activity_at: "2026-12-01T12:00:00Z", ...over });
const due = [{ id: "r1", text: "Decide on the export", due_at: "2026-12-21T09:00:00Z", shown_at: "2026-12-21T09:00:03Z", revision: 2 }];
let listed: Conversation[] = [];
let host: HTMLDivElement;

beforeEach(() => {
  localStorage.clear();
  attentionState.value = {};
  calls.length = 0;
  activeProfileId.value = "default";
  home.value = { home: "/h", generation: 0 } as never;
  connection.value = "connected";
  host = document.body.appendChild(document.createElement("div"));
});
afterEach(() => {
  render(null, host);
  host.remove();
});

test("a due reminder keeps every kind of conversation in Needs you; the Resident keeps its row", () => {
  togglePin("default", "pinned");
  const list = [
    conv("resident", { resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } }, reminders: due }),
    conv("pinned", { reminders: due }),
    conv("selected", { reminders: due }),
    conv("running", { active: true, reminders: due }),
    conv("background", { background: true, reminders: due }),
    conv("slack", { origin: "slack", reminders: due }),
    conv("plain"),
  ];
  const groups = Object.fromEntries(groupConversations("default", list, "selected", now).map((g) => [g.label, g.rows.map((c) => c.id)]));
  expect(groups).toEqual({ Resident: ["resident"], "Needs you": ["pinned", "selected", "running", "background", "slack"], Earlier: ["plain"] });
});

test("reading does not clear it, Background does not hide it, only the daemon's list ends it", () => {
  const c = conv("c", { background: true, reminders: due, last_run: { id: "r", status: "completed" } });
  const store = profileStore("default");
  store.conversations.value = [c];
  observe("default", [c]);
  seen("default", "c", 9, c.last_run);
  ingest({ seq: 1, cursor: "1", profile_id: "default", conversation_id: "c", kind: "snapshot.invalidate", payload: { reason: "background_enabled" } }, null);
  expect(attention("default", "c")).toBe("reminder");
  expect(unseen("default", "c")).toBeNull();
  store.conversations.value = [{ ...c, reminders: undefined }];
  expect(attention("default", "c")).toBeNull();
});

const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>(".reminder-actions button")].find((b) => b.textContent!.trim() === label)!;

test("the card answers the showing it shows and reports a conflict", async () => {
  const store = profileStore("default");
  listed = [conv("c")];
  render(<ReminderCard store={store} conversation={conv("c", { reminders: due })} reminder={due[0]} />, host);
  expect(host.querySelector(".reminder")!.textContent).toContain("Decide on the export");
  button("Mark as done").click();
  await vi.waitFor(() => expect(store.conversations.value.map((x) => x.reminders)).toEqual([undefined]));
  expect(calls).toEqual([["done", ["default", "req", "c", "r1", 2]]]);

  await vi.waitFor(() => expect(button("Snooze").disabled).toBe(false));
  button("Snooze").click();
  await vi.waitFor(() => expect(document.querySelector("#mi-morning")).toBeTruthy());
  document.querySelector<HTMLButtonElement>("#mi-morning")!.click();
  await vi.waitFor(() => expect(announcement.value).toContain("already answered"));
  await vi.waitFor(() => expect(host.querySelector(".reminder-error")!.textContent).toContain("already answered"));
  expect(calls[1]).toEqual(["snooze", ["default", "req", "c", "r1", 2, tomorrowMorning().toISOString()]]);
});

test("Kick off sends once, in the mode Send would use", async () => {
  const store = profileStore("default");
  for (const [over, mode] of [[{}, "follow_up"], [{ active: true }, "steer"], [{ active: true, origin: "slack" }, "follow_up"]] as const) {
    calls.length = 0;
    render(<ReminderCard key={mode + JSON.stringify(over)} store={store} conversation={conv("c", over)} reminder={due[0]} />, host);
    await vi.waitFor(() => expect(button("Kick off").disabled).toBe(false));
    button("Kick off").click();
    await vi.waitFor(() => expect(button("Kick off").disabled).toBe(true));
    button("Kick off").click();
    await vi.waitFor(() => expect(button("Kick off").disabled).toBe(false));
    expect(calls).toEqual([["kick", ["default", "req", "c", "r1", 2, mode, 0]]]);
  }
  const off = conv("c", { resident: { mode: "off", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } });
  render(<ReminderCard key="off" store={store} conversation={off} reminder={due[0]} />, host);
  expect([button("Kick off").disabled, button("Mark as done").disabled]).toEqual([true, false]);
});

test("cards sit in the feed at the time they were shown", () => {
  const r = (id: string, at: number) => ({ ...due[0], id, shown_at: new Date(at).toISOString() });
  const rows = [{ at: 1000, node: "a" }, { node: "a-end" }, { at: 3000, node: "b" }, { at: 5000, node: "c" }];
  expect(interleave(rows, [r("late", 9000), r("mid", 2000), r("old", 10)], (x) => x.id)).toEqual(["old", "a", "a-end", "mid", "b", "c", "late"]);
  expect(interleave(rows, undefined, (x) => x.id)).toEqual(["a", "a-end", "b", "c"]);
});

test("the button counts the cards that are off screen, once the feed is loaded", () => {
  const store = profileStore("default");
  const two = [due[0], { ...due[0], id: "r2" }];
  const c = conv("hidden", { reminders: two });
  expect(hiddenReminders("default", c)).toEqual([]);
  transcript("default", "hidden").loaded.value = true;
  render(<HiddenReminders store={store} conversation={c} />, host);
  expect(host.textContent).toBe("2 reminders");
  const stop = watchCard("r1/2", host);
  expect(hiddenReminders("default", c).map((r) => r.id)).toEqual(["r2"]);
  stop();
  expect(visibleCards.value).toEqual({});
});

test("the button walks through the cards off screen and stops when the reader leaves", async () => {
  const at = (id: string, minute: number) => ({ ...due[0], id, shown_at: new Date(now + minute * 60_000).toISOString() });
  const c = conv("walk", { reminders: [at("w1", 1), at("w2", 2), at("w3", 3)] });
  const rows = transcript("default", "walk");
  rows.loaded.value = true;
  const page = reading(readingKey("default", "walk"));
  const seenCards: string[] = [];
  vi.spyOn(page, "reveal").mockImplementation((n) => void seenCards.push(n.dataset.reminder!));
  host.innerHTML = c.reminders!.map((r) => `<section data-reminder="${r.id}/2"></section>`).join("");
  for (let i = 0; i < 4; i++) await revealNext("default", c);
  expect(seenCards).toEqual(["w1/2", "w2/2", "w3/2", "w1/2"]);
  page.follow();
  await revealNext("default", c);
  expect(seenCards.at(-1)).toBe("w1/2");
  const jump = revealNext("default", c);
  page.follow();
  await jump;
  expect(seenCards).toHaveLength(5);
});

test("a card taller than the page counts as on screen", () => {
  const e = (ratio: number, height: number) => ({ intersectionRatio: ratio, intersectionRect: { height } as DOMRect, rootBounds: { height: 600 } as DOMRect });
  expect([e(0.5, 40), e(0.3, 600), e(0.3, 100), e(0, 0)].map(onScreen)).toEqual([true, true, false, false]);
});

test("snooze times are local wall-clock choices", () => {
  const at = new Date(2026, 11, 31, 23, 30).getTime();
  expect(tomorrowMorning(at)).toEqual(new Date(2027, 0, 1, 9));
  expect(inOneHour(at).getTime() - at).toBe(3_600_000);
  expect(when(tomorrowMorning(at), at)).toBe("Tomorrow 09:00");
  expect(when(new Date(at), at)).toBe("Today 23:30");
  expect(localInput(new Date(2027, 0, 2, 8, 5))).toBe("2027-01-02T08:05");
  expect(parseInput("2027-01-02T08:05", at)).toEqual(new Date(2027, 0, 2, 8, 5));
  expect(parseInput("2026-12-31T23:30", at)).toBeNull();
  expect(parseInput("", at)).toBeNull();
});
