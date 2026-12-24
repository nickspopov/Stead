// Goals: "/goal" in the composer, the question before a goal is replaced, the
// line and the card. The daemon's list is the only source of what is shown.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation, Goal, Receipt } from "../src/bridge/types";
import type { GoalInput, SubmitFn } from "../src/composer/receipts";

const calls: unknown[][] = [];
let refuse: unknown = null;
let after: () => void = () => {};
vi.mock("../src/bridge/wails", async (original) => ({
  ...(await original<typeof import("../src/bridge/wails")>()),
  requestID: () => "req",
  GoalCommand: async (...args: unknown[]) => {
    calls.push(args.slice(2));
    after();
    if (refuse) throw refuse;
    return { status: "settled" };
  },
  GoalEdit: async (...args: unknown[]) => {
    calls.push(["edit", ...args.slice(3)]);
    await new Promise((r) => setTimeout(r));
    after();
    if (refuse) throw refuse;
    return { status: "settled" };
  },
  Conversations: async () => ({ conversations: listed }),
}));

const { Composer } = await import("../src/composer/composer");
const receipts = await import("../src/composer/receipts");
const { parseGoal, goalWord } = await import("../src/composer/slash");
const { sentFor, outbox } = await import("../src/composer/outbox");
const { goalCard, goalEdits, goalTime, measures } = await import("../src/goal/state");
const { notice } = await import("../src/shell/notice");
const { configureTranscriptAPI } = await import("../src/state/transcript");
const { activeProfileId, connection, home, profileStore } = await import("../src/state/profile");
configureTranscriptAPI(() => ({}) as never);

const goal = (over: Partial<Goal> = {}): Goal => ({
  id: "g1", text: "Ship it", revision: "r1", state: "active", set_by: "owner", set_at: "2026-12-21T09:00:00Z", as_of: new Date().toISOString(), elapsed_ms: 72 * 60_000, turns: 18, tokens: 1_400_000, ...over,
});
const conversation = (g?: Goal): Conversation => ({ id: "c", name: "c", title: "c", origin: "local", writable: true, active: false, model: { provider: "p", model: "m" }, goal: g });

let listed: Conversation[] = [];
let root: HTMLDivElement;
let sent: { id: string; text: string; mode: string; files: readonly string[]; goal?: GoalInput }[];
let answer: (id: string) => Promise<Receipt>;
let files: string[];
let c: ReturnType<typeof receipts.create>;
const store = () => profileStore("default");

/** Page renders the composer from the list, as the pane does. */
function Page({ capabilities }: { capabilities: string[] }) {
  const submit: SubmitFn = (id, _conversation, text, mode, attachments, _epoch, _reply, goal) => (sent.push({ id, text, mode, files: attachments, goal }), answer(id));
  return h(Composer, { profileId: "default", conversation: store().conversations.value[0], composer: c, capabilities, submit });
}
async function show(g?: Goal, capabilities = ["goal"]) {
  listed = [conversation(g)];
  store().conversations.value = listed;
  await act(() => render(h(Page, { capabilities }), root));
}
const flush = () => act(() => new Promise((r) => setTimeout(r, 5)));
const area = () => root.querySelector("textarea")!;
async function type(text: string, pasted = false) {
  await act(() => {
    if (pasted) area().dispatchEvent(new Event("paste", { bubbles: true }));
    area().value = text;
    area().dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function say(text: string, pasted = false) {
  await type(text, pasted);
  await act(() => void area().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
  await flush();
}
const button = (label: string, inside: ParentNode = root) => [...inside.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label || b.getAttribute("aria-label") === label);
const press = async (label: string, inside?: ParentNode) => (await act(() => button(label, inside)!.click()), await flush(), await flush());
const line = () => root.querySelector(".goal .goal-main")?.textContent;
const card = () => root.querySelector<HTMLElement>(".goal-card");

beforeEach(() => {
  localStorage.clear();
  calls.length = 0;
  refuse = null;
  after = () => {};
  sent = [];
  files = [];
  answer = async (id) => ({ request_id: id, status: "accepted", work_id: `w-${id}` }) as Receipt;
  outbox.value = {};
  goalCard.value = null;
  goalEdits.value = {};
  notice.value = null;
  activeProfileId.value = "default";
  home.value = { home: "/h", generation: 0 } as never;
  connection.value = "connected";
  let n = 0;
  c = receipts.create(() => `req-${++n}`, () => Promise.resolve(), { attachments: () => files });
  root = document.body.appendChild(document.createElement("div"));
});
afterEach(() => {
  render(null, root);
  root.remove();
});

test("parseGoal takes many lines, blank lines before and only the word itself", () => {
  expect(parseGoal("\n/goal Clone the repository\nand read AGENTS.md")).toBe("Clone the repository\nand read AGENTS.md");
  expect(parseGoal("/goal")).toBe("");
  expect(parseGoal("/stead goal ship it")).toBe("ship it");
  expect(goalWord(parseGoal("/goal pause "))).toBe("pause");
  expect(goalWord(parseGoal("/goal pause the job"))).toBeUndefined();
  for (const text of ["/goals", "goal x", "say /goal x", "text\n/goal x"]) {
    expect(parseGoal(text)).toBeNull();
  }
});

test("a goal of many lines, also a pasted one, is sent as a goal and never as text", async () => {
  await show();
  await type("\n/goal Ship it\nuntil all tests pass", true);
  expect(root.textContent).toContain("Sets a goal");
  files = ["a1"];
  await say("\n/goal Ship it\nuntil all tests pass", true);
  expect(sent).toEqual([{ id: "req-1", text: "Ship it\nuntil all tests pass", mode: "follow_up", files: ["a1"], goal: {} }]);
  expect(area().value).toBe("");
  expect(sentFor("default/c")[0].goal).toEqual({});
});

test("without the capability nothing is sent and the text stays", async () => {
  await show(undefined, []);
  await say("/goal ship it");
  expect(sent).toEqual([]);
  expect(area().value).toBe("/goal ship it");
  expect(root.querySelector(".composer-hint.error")!.textContent).toContain("cannot set goals yet");
});

test("an unfinished goal is replaced only after the question; Keep leaves the draft", async () => {
  await show(goal({ state: "paused", reason: "step_limit" }));
  await say("/goal another");
  expect(sent).toEqual([]);
  expect(root.querySelector(".goal-ask")!.textContent).toContain("Ship it");
  await press("Keep the old one");
  expect(root.querySelector(".goal-ask")).toBeNull();
  expect(area().value).toBe("/goal another");
  await say("/goal another");
  await press("Replace");
  expect(sent).toMatchObject([{ text: "another", goal: { replaces: "g1" } }]);
  // A reached goal needs no question.
  await show(goal({ state: "reached" }));
  await say("/goal a third");
  expect(sent[1]).toMatchObject({ text: "a third", goal: {} });
});

test("while the question is open, Return in the field confirms nothing and an edited draft is sent only as it reads then", async () => {
  await show(goal());
  await say("/goal another");
  const enter = (el: Element) => act(() => void el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
  await enter(area());
  await enter(area());
  expect(sent).toEqual([]);
  expect(root.querySelector(".goal-ask")).toBeTruthy();
  expect(document.activeElement).toBe(button("Keep the old one"));
  // An edit takes the question back; the next one is about the new text.
  await type("/goal another one");
  expect(root.querySelector(".goal-ask")).toBeNull();
  await enter(area());
  expect(sent).toEqual([]);
  await press("Replace");
  expect(sent).toMatchObject([{ text: "another one", goal: { replaces: "g1" } }]);
});

test("a goal set elsewhere meanwhile brings the message back with the question", async () => {
  await show();
  answer = () => Promise.reject({ code: "conflict", message: "already has a goal", retryable: false, details: { reason: "goal_active", goal_id: "g9" } });
  listed = [conversation(goal({ id: "g9", text: "From the phone" }))];
  await say("/goal mine\nof two lines");
  await flush();
  expect(area().value).toBe("/goal mine\nof two lines");
  expect(sentFor("default/c")).toEqual([]);
  expect(root.querySelector(".goal-ask")!.textContent).toContain("From the phone");
  answer = async (id) => ({ request_id: id, status: "accepted" }) as Receipt;
  await press("Replace");
  expect(sent.map((s) => [s.id, s.text, s.goal])).toEqual([["req-1", "mine\nof two lines", {}], ["req-2", "mine\nof two lines", { replaces: "g9" }]]);
});

test("a refused goal is the saved draft again; next to another draft it is never mixed with it", async () => {
  await show();
  answer = () => Promise.reject({ code: "conflict", message: "another goal is already waiting", retryable: false, details: { reason: "goal_queued" } });
  await say("/goal ship it");
  expect(area().value).toBe("/goal ship it");
  expect(receipts.draft(c, "c")).toBe("/goal ship it");
  expect(root.textContent).toContain("The goal was not set: another goal is already waiting");
  expect(sentFor("default/c")).toEqual([]);
  expect(receipts.messages(c, "c")).toEqual([]);
  // The owner types on before the refusal comes.
  let fail = () => {};
  answer = () => new Promise((_, reject) => (fail = () => reject({ code: "conflict", message: "no", retryable: false })));
  await say("/goal ship it");
  await type("an ordinary draft");
  fail();
  await flush();
  const { actions } = await import("../src/composer/outbox");
  await act(() => actions.get("default/c")!.edit(sentFor("default/c")[0]));
  expect(area().value).toBe("an ordinary draft");
  expect(sentFor("default/c")).toHaveLength(1);
  expect(receipts.messages(c, "c")).toMatchObject([{ text: "ship it", goal: {}, state: "failed" }]);
  await type("");
  await act(() => actions.get("default/c")!.edit(sentFor("default/c")[0]));
  expect(area().value).toBe("/goal ship it");
});

test("/queue /goal sets a goal for the next turn, not a text", async () => {
  await show();
  await say("/queue /goal ship it");
  expect(sent).toMatchObject([{ text: "ship it", mode: "follow_up", goal: {} }]);
});

test("an unknown outcome repeats the same request as a goal, also after a reload", async () => {
  const storage = localStorage;
  let n = 0;
  c = receipts.create(() => `req-${++n}`, () => Promise.resolve(), { storage, profileId: "default" });
  await show();
  answer = () => Promise.reject({ code: "unavailable", message: "lost", retryable: true });
  await say("/goal ship it");
  expect(sentFor("default/c")[0].state).toBe("unknown");
  const reloaded = receipts.create(() => "other", () => Promise.resolve(), { storage, profileId: "default" });
  const again: unknown[] = [];
  await receipts.retry(reloaded, "c", receipts.pendingFor(reloaded, "c")!.requestID, async (...args) => (again.push(args[0], args[2], args[7]), { status: "accepted" }) as unknown as Receipt);
  expect(again).toEqual(["req-1", "ship it", {}]);
});

test("the words act on the goal there is; without one they say so", async () => {
  await show();
  await say("/goal pause");
  expect(root.textContent).toContain("There is no goal to pause here.");
  await say("/goal");
  expect(root.textContent).toContain("There is no goal here yet.");
  await show(goal());
  for (const word of ["pause", "resume", "clear"]) await say(`/goal ${word}`);
  expect(calls).toEqual([["c", "goal.pause", "g1"], ["c", "goal.resume", "g1"], ["c", "goal.clear", "g1"]]);
  expect(sent).toEqual([]);
  await say("/goal");
  expect(card()!.textContent).toContain("Ship it");
  expect(area().value).toBe("");
});

test("the line tells each state apart and offers what fits it", async () => {
  await show(goal());
  expect(line()).toBe("Ship it1h 12m · 18 turns");
  expect(button("Pause the goal")).toBeTruthy();
  await show(goal({ state: "paused", reason: "step_limit" }));
  expect(line()).toBe("Goal pausedShip itstep limit");
  expect(button("Resume")).toBeTruthy();
  await show(goal({ state: "paused", reason: "budget", token_budget: 5 }));
  expect(button("Resume")).toBeUndefined();
  await show(goal({ state: "idle", reason: "waiting" }));
  expect(line()).toBe("Goal waitingShip itfor you");
  await act(() => root.querySelector<HTMLButtonElement>(".goal-main")!.click());
  expect([...card()!.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["Edit", "Resume", "Clear"]);
  await act(() => root.querySelector<HTMLButtonElement>(".goal-main")!.click());
  await show(goal({ state: "idle", reason: "scheduled" }));
  expect(line()).toBe("Goal waitingShip itfor its schedule");
  await show(goal({ state: "idle", reason: "failed" }));
  expect(line()).toBe("Goal waitingShip itlast turn failed");
  await show(goal({ state: "reached", elapsed_ms: 134 * 60_000, turns: 31 }));
  expect(line()).toBe("Goal reachedShip it2h 14m · 31 turns");
  after = () => (listed = [conversation()]);
  await press("Close");
  expect(calls.at(-1)).toEqual(["c", "goal.close", "g1"]);
  expect(root.querySelector(".goal")).toBeNull();
});

test("time and turns of an earlier release are left out, not shown as zero", () => {
  expect(measures(goal({ elapsed_ms: undefined, turns: undefined }), Date.now())).toBe("");
  expect([goalTime(30_000), goalTime(5 * 60_000), goalTime(65 * 60_000), goalTime(51 * 3_600_000)]).toEqual(["<1m", "5m", "1h 05m", "2d 03h"]);
  const g = goal({ as_of: "2026-12-21T09:00:00Z", elapsed_ms: 60_000, turns: 1 });
  const later = Date.parse("2026-12-21T09:10:00Z");
  expect(measures(g, later)).toBe("11m · 1 turn");
  expect(measures({ ...g, state: "paused" }, later)).toBe("1m · 1 turn");
});

test("a failed action says why and shows the goal as it is now", async () => {
  await show(goal());
  refuse = { code: "conflict", message: "x", details: { reason: "goal_changed" } };
  after = () => (listed = [conversation(goal({ id: "g2", text: "Newer" }))]);
  await press("Pause the goal");
  expect(notice.value!.text).toContain("changed elsewhere");
  expect(line()).toContain("Newer");
});

test("Edit names the text it was made from; a text changed elsewhere is shown and mine is kept", async () => {
  await show(goal());
  await act(() => root.querySelector<HTMLButtonElement>(".goal-main")!.click());
  expect(card()!.textContent).toContain("1.40M tokens, no limit");
  await press("Edit", card()!);
  const edit = () => card()!.querySelector("textarea")!;
  const write = (text: string) => act(() => ((edit().value = text), void edit().dispatchEvent(new Event("input", { bubbles: true }))));
  await write("Ship it twice");
  refuse = { code: "conflict", message: "x", details: { reason: "goal_changed" } };
  after = () => (listed = [conversation(goal({ text: "Ship it now", revision: "r2" }))]);
  await press("Save", card()!);
  expect(calls.at(-1)).toEqual(["edit", "g1", "r1", "Ship it twice"]);
  expect(card()!.textContent).toContain("It now reads: Ship it now");
  expect(edit().value).toBe("Ship it twice");
  await press("Edit the current goal", card()!);
  refuse = null;
  after = () => (listed = [conversation(goal({ text: "Ship it twice", revision: "r3" }))]);
  await press("Save", card()!);
  expect(calls.at(-1)).toEqual(["edit", "g1", "r2", "Ship it twice"]);
  expect(card()!.querySelector("textarea")).toBeNull();
  // The answer of an edit that arrived was lost: its text is there, so it is no error.
  await press("Edit", card()!);
  await write("Ship it thrice");
  refuse = { code: "conflict", message: "x", details: { reason: "goal_changed" } };
  after = () => (listed = [conversation(goal({ text: "Ship it thrice", revision: "r4" }))]);
  await press("Save", card()!);
  expect(card()!.querySelector("textarea")).toBeNull();
});

test("an unsaved edit survives a closed card and a goal that is gone, and is fixed while it is saved", async () => {
  await show(goal());
  const open = () => act(() => root.querySelector<HTMLButtonElement>("button.goal-main")!.click());
  await open();
  await press("Edit", card()!);
  const edit = () => card()!.querySelector("textarea")!;
  await act(() => ((edit().value = "Ship it twice"), void edit().dispatchEvent(new Event("input", { bubbles: true }))));
  await open();
  expect(card()).toBeNull();
  await open();
  expect(edit().value).toBe("Ship it twice");
  let locked = false;
  refuse = { code: "conflict", message: "x", details: { reason: "goal_changed" } };
  after = () => ((locked = edit().readOnly), (listed = [conversation(goal({ id: "g2", text: "Newer" }))]));
  await press("Save", card()!);
  expect(locked).toBe(true);
  expect(root.querySelector("[data-probe=goal-lost-edit]")!.textContent).toContain("Ship it twice");
  expect(root.textContent).toContain("Newer");
  await press("Discard the text");
  expect(root.querySelector("[data-probe=goal-lost-edit]")).toBeNull();
});

test("a goal that cannot be read is unknown, not gone: the shown one, its edit and a draft stay", async () => {
  const { refreshList } = await import("../src/shell/data");
  const read = async (c: Conversation) => {
    listed = [c];
    await act(async () => void (await refreshList(store())));
    await flush();
  };
  const unread: Conversation = { ...conversation(), goal_unavailable: true };
  // Never read here. What was said of the goal before does not stay.
  await show();
  await say("/goal pause");
  expect(root.textContent).toContain("There is no goal");
  await read(unread);
  expect(root.textContent).not.toContain("There is no goal");
  expect(root.querySelector("[data-probe=goal-unavailable]")!.textContent).toContain("Goal unavailable");
  for (const text of ["/goal", "/goal pause", "/goal another", "/queue /goal another"]) {
    await say(text);
    expect(root.querySelector(".composer-hint.error")!.textContent).toContain("cannot read the goal");
    expect(area().value).toBe(text.replace("/queue ", ""));
  }
  expect(root.textContent).not.toContain("There is no goal");
  expect(root.textContent).not.toContain("Sets a goal");
  expect([sent, calls]).toEqual([[], []]);
  // Shown before, with a question and then with an edit.
  await read(conversation(goal()));
  await say("/goal another");
  expect(root.querySelector(".goal-ask")).toBeTruthy();
  await read(unread);
  expect(root.querySelector(".goal-ask")).toBeNull();
  expect(line()).toContain("as last read");
  await read(conversation(goal()));
  await act(() => root.querySelector<HTMLButtonElement>("button.goal-main")!.click());
  await press("Edit", card()!);
  const edit = () => card()!.querySelector("textarea")!;
  await act(() => ((edit().value = "Ship it twice"), void edit().dispatchEvent(new Event("input", { bubbles: true }))));
  await read(unread);
  await read(unread);
  expect(line()).toBe("Goal unavailableShip itas last read");
  expect(edit().value).toBe("Ship it twice");
  expect(card()!.textContent).toContain("cannot read the goal");
  expect(button("Save", card()!)!.disabled).toBe(true);
  expect(button("Pause the goal")).toBeUndefined();
  expect(root.querySelector("[data-probe=goal-lost-edit]")).toBeNull();
  await act(() => root.querySelector<HTMLButtonElement>("button.goal-main")!.click()); // its field comes before the composer's
  await say("/goal another");
  expect(area().value).toBe("/goal another");
  expect(root.querySelector(".goal-ask")).toBeNull();
  expect([sent, calls]).toEqual([[], []]);
  await say("/goal pause");
  expect(calls).toEqual([]);
  await say("/goal clear"); // the host checks the id, so a known goal can still go
  expect(calls).toEqual([["c", "goal.clear", "g1"]]);
  // An edit whose goal is not in the list any more is not called gone either.
  await show();
  await act(() => void (store().conversations.value = [unread]));
  expect(root.querySelector("[data-probe=goal-lost-edit]")!.textContent).toContain("cannot be read now");
  // An event during the read keeps the row, but not the claim that its goal is known.
  const { invalidateList } = await import("../src/shell/data");
  store().conversations.value = [conversation()];
  listed = [unread];
  const seen: unknown[] = [];
  const stop = store().conversations.subscribe((rows) => void seen.push(rows[0].goal_unavailable));
  await act(async () => {
    const reading = refreshList(store());
    invalidateList(store(), "c");
    await reading;
  });
  stop();
  expect(seen.slice(0, 2)).toEqual([undefined, true]);
  // Read again.
  await read(conversation(goal()));
  expect(line()).toBe("Ship it1h 12m · 18 turns");
  if (!card()) await act(() => root.querySelector<HTMLButtonElement>("button.goal-main")!.click());
  expect(edit().value).toBe("Ship it twice");
  await read(conversation());
  expect(root.querySelector("[data-probe=goal-lost-edit]")!.textContent).toContain("is gone");
});

test("a save that ends after the card was opened again leaves the newer text", async () => {
  await show(goal());
  const open = () => act(() => root.querySelector<HTMLButtonElement>("button.goal-main")!.click());
  const write = (text: string) => act(() => ((card()!.querySelector("textarea")!.value = text), void card()!.querySelector("textarea")!.dispatchEvent(new Event("input", { bubbles: true }))));
  await open();
  await press("Edit", card()!);
  await write("Ship it twice");
  await act(() => button("Save", card()!)!.click());
  await open();
  await open();
  await write("Ship it thrice");
  await flush();
  await flush();
  expect(card()!.querySelector("textarea")!.value).toBe("Ship it thrice");
  // The text belongs to its goal: a replacement does not offer it as its own.
  await show(goal({ id: "g2", text: "Newer" }));
  if (!card()) await open();
  expect(card()!.querySelector("textarea")).toBeNull();
  expect(button("Edit", card()!)!.disabled).toBe(true);
  expect(root.querySelector("[data-probe=goal-lost-edit]")!.textContent).toContain("Ship it thrice");
  await press("Discard the text");
});

test("a goal refused after its conversation left the screen is its saved draft", async () => {
  await show();
  let fail = () => {};
  answer = () => new Promise((_, reject) => (fail = () => reject({ code: "conflict", message: "no", retryable: false })));
  await say("/goal ship it");
  await act(() => render(null, root));
  fail();
  await flush();
  expect(receipts.draft(c, "c")).toBe("/goal ship it");
  expect(sentFor("default/c")).toEqual([]);
});

test("a goal refused after leaving its conversation and coming back is in the field again", async () => {
  await show();
  let fail = () => {};
  answer = () => new Promise((_, reject) => (fail = () => reject({ code: "conflict", message: "no", retryable: false })));
  await say("/goal ship it");
  await act(() => render(null, root));
  await show();
  expect(area().value).toBe("");
  fail();
  await flush();
  expect(area().value).toBe("/goal ship it");
  expect(receipts.draft(c, "c")).toBe("/goal ship it");
  expect(root.textContent).toContain("The goal was not set");
});

test("a refused goal with files, or next to a draft that another tab writes, stays a message with all it has", async () => {
  const tab = () => receipts.create(() => `req-${Math.random()}`, () => Promise.resolve(), { storage: localStorage, profileId: "default", attachments: () => files });
  c = tab();
  await show();
  answer = () => Promise.reject({ code: "conflict", message: "no", retryable: false });
  files = ["a1"];
  await say("/goal ship it");
  expect(area().value).toBe("");
  expect(receipts.messages(tab(), "c")).toMatchObject([{ text: "ship it", goal: {}, attachments: ["a1"], state: "failed" }]);
  files = [];
  let fail = () => {};
  answer = () => new Promise((_, no) => (fail = () => no({ code: "conflict", message: "no", retryable: false })));
  await say("/goal another");
  receipts.setDraft(tab(), "c", "typed in the other tab");
  fail();
  await flush();
  expect(receipts.draft(tab(), "c")).toBe("typed in the other tab");
  expect(sentFor("default/c").map((s) => [s.text, s.state])).toEqual([["ship it", "failed"], ["another", "failed"]]);
});

test("a goal refused here after another tab has settled it is not the draft again", async () => {
  const tab = () => receipts.create(() => "req-1", () => Promise.resolve(), { storage: localStorage, profileId: "default" });
  c = tab();
  await show();
  let fail = () => {};
  answer = () => new Promise((_, no) => (fail = () => no({ code: "conflict", message: "no", retryable: false })));
  await say("/goal ship it");
  receipts.dismiss(tab(), "c", "req-1");
  fail();
  await flush();
  expect([area().value, receipts.draft(tab(), "c")]).toEqual(["", ""]);
});
