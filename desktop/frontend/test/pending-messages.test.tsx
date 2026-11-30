// Pending owner messages at the transcript tail (composer/outbox.ts, transcript/pending.tsx):
// send → pending → confirmed by the history row, queued order, failures; the composer keeps its shape.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test } from "vitest";
import type { Conversation, Receipt } from "../src/bridge/types";
import { Composer } from "../src/composer/composer";
import { bubbles, outbox, reconcile, type Sent } from "../src/composer/outbox";
import * as receipts from "../src/composer/receipts";
import { running } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, transcript } from "../src/state/transcript";
import type { Item } from "../src/transcript/completeness";
import { PendingMessages } from "../src/transcript/pending";
import type { QueueItem } from "../src/work/api";
import { workData } from "../src/work/state";

const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));
home.value = { home: "/h" } as never;
connection.value = "connected";

const owner = (id: number, text: string): Item => ({ kind: "row", key: `m${id}`, order: id, row: { id, kind: "user", text: { text, bytes: text.length }, source: { kind: "owner" } } });
const queued = (work_id: string, text: string, mode = "follow_up"): QueueItem => ({ work_id, mode, preview: { text, bytes: text.length }, created_at: "" });
const sent = (requestID: string, text: string, more: Partial<Sent> = {}): Sent => ({ requestID, text, mode: "follow_up", attachments: [], after: 10, state: "accepted", ...more });

const pend = (...a: Parameters<typeof reconcile>) => reconcile(...a).pending;

test("an owner row after the send confirms the message; an older identical row does not", () => {
  const list = [sent("r1", "hello")];
  expect(pend(list, [owner(10, "hello")], [], true)).toEqual([{ ...list[0], seen: true }]);
  expect(reconcile(list, [owner(10, "hello"), owner(11, " hello ")], [], true)).toEqual({ pending: [], rows: [11] });
});

test("one row confirms one message, in send order", () => {
  const list = [sent("r1", "again", { seen: true }), sent("r2", "again", { seen: true })];
  expect(reconcile(list, [owner(11, "again")], [], true)).toEqual({ pending: [list[1]], rows: [11] });
});

test("a claimed row never confirms another message on a later call", () => {
  const list = [sent("r1", "again", { state: "unknown" }), sent("r2", "again", { state: "unknown" })];
  const history = [owner(11, "again")];
  const once = reconcile(list, history, [], true);
  const taken = new Set(once.rows);
  expect(pend(once.pending, history, [], true, taken)).toBe(once.pending);
  expect(pend(once.pending, [...history, owner(12, "again")], [], true, taken)).toEqual([]);
});

test("a truncated row confirms by prefix, and only one of two messages sharing that prefix", () => {
  const row = owner(11, "long");
  if (row.kind === "row") row.row.text!.truncated = true;
  expect(pend([sent("r1", "long message")], [row], [], true)).toEqual([]);
  const two = [sent("r1", "long message A", { state: "unknown" }), sent("r2", "long message B", { state: "unknown" })];
  const once = reconcile(two, [row], [], true);
  expect(once.pending).toEqual([two[1]]);
  expect(pend(once.pending, [row], [], true, new Set(once.rows))).toBe(once.pending);
});

test("queued work shows in queue order, merged with its local message, then messages not admitted", () => {
  const list = [sent("r1", "first local", { workID: "w2" }), sent("r2", "rejected", { state: "failed", error: "no" }), sent("r3", "on its way", { state: "sending" })];
  const queue = [queued("w1", "from Slack"), queued("w2", "first loc", "steer")];
  expect(bubbles(list, queue).map((b) => [b.key, b.text, b.state, b.mode])).toEqual([
    ["w1", "from Slack", "queued", "follow_up"],
    ["r1", "first local", "queued", "steer"],
    ["r2", "rejected", "failed", "follow_up"],
    ["r3", "on its way", "sending", "follow_up"],
  ]);
});

test("admitted work that left the queue with no row and no run was cancelled", () => {
  const list = [sent("r1", "later", { workID: "w1" })];
  const seen = pend(list, [], [queued("w1", "later")], true);
  expect(seen).toEqual([{ ...list[0], seen: true, queued: true }]);
  // Cancelled from the queue: gone at once, also while a run is active.
  expect(pend(seen, [], [], true)).toEqual([]);
  // Taken by the run without ever being seen queued: kept until its row or the run ends.
  const taken = pend(list, [], [], true);
  expect(pend(taken, [], [], true)).toBe(taken);
  expect(pend(taken, [], [], false)).toEqual([]);
  // A failed or unknown message is never dropped by the queue.
  const kept = [sent("r2", "x", { state: "failed", seen: true }), sent("r3", "y", { state: "unknown" })];
  expect(pend(kept, [], [], false)).toBe(kept);
});

// The composer and the pending view mounted together, as in the conversation pane.
const conv: Conversation = { id: "c1", title: "t", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false };
let root: HTMLElement;
let posted: { id: string; text: string; attachments: string[] }[];
let answer: (id: string) => Promise<Receipt>;
let c: receipts.Composer;
let ready: string[];

async function mount(composer?: receipts.Composer) {
  let n = 0;
  c = composer ?? receipts.create(() => `req-${++n}`, () => Promise.resolve(), { attachments: () => ready });
  const submit: receipts.SubmitFn = (id, _conv, text, _mode, attachments) => (posted.push({ id, text, attachments: [...attachments] }), answer(id));
  const lookup: receipts.LookupFn = (id) => answer(id);
  await act(() =>
    render(
      h("div", null, h(PendingMessages, { profileId: "default", conversation: conv }), h(Composer, { profileId: "default", conversation: conv, composer: c, capabilities: [], submit, lookup })),
      root,
    ),
  );
}

beforeEach(() => {
  localStorage.clear();
  root = document.createElement("div");
  document.body.appendChild(root);
  posted = [];
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}` } as Receipt);
  outbox.value = {};
  running.value = { default: ["c1"] };
  ready = [];
  const store = transcript("default", "c1");
  store.items.value = [owner(5, "earlier")];
  store.newest.value = 5;
  store.loaded.value = true;
  workData(profileStore("default")).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: true, error: "", fetchedAt: 0 };
});
afterEach(() => {
  render(null, root);
  root.remove();
});

const area = () => root.querySelector("textarea")!;
const shown = () => Array.from(root.querySelectorAll(".pending-msgs .item"), (e) => `${e.getAttribute("data-pending")}:${e.querySelector(".bubble")!.textContent}`);
const buttons = () => Array.from(root.querySelectorAll(".pending-msgs button"), (b) => b.getAttribute("aria-label") ?? b.textContent);
const flush = () => act(() => new Promise((r) => setTimeout(r, 0)));
async function send(text: string) {
  await act(() => {
    area().value = text;
    area().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => void area().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
}
const composerShape = () => Array.from(root.querySelector(".composer")!.children, (e) => e.className || e.tagName).join(",");

test("send → pending at once → queued → confirmed by its row; the composer keeps its shape", async () => {
  let resolve!: (r: Receipt) => void;
  answer = (id) => new Promise((ok) => (resolve = () => ok({ request_id: id, status: "accepted", work_id: "w1" } as Receipt)));
  await mount();
  const shape = composerShape();
  await send("ship it");
  expect(area().value).toBe("");
  expect(shown()).toEqual(["sending:ship it"]);
  resolve({} as Receipt);
  await flush();
  await act(() => void (workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: { c1: [queued("w1", "ship it")] } }));
  expect(shown()).toEqual(["queued:ship it"]);
  expect(buttons()).toEqual(["Cancel queued input…"]);
  expect(composerShape()).toBe(shape);
  // The run takes it: it leaves the queue (the bubble goes, as for a cancel) and its row arrives, with no duplicate.
  await act(() => void (workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: {} }));
  await flush();
  expect(shown()).toEqual([]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "ship it")]));
  await flush();
  expect(shown()).toEqual([]);
  expect(outbox.value).toEqual({});
  expect(composerShape()).toBe(shape);
});

test("a rejected message stays as a failed bubble with Retry, Edit and Remove", async () => {
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "conversation is busy" } as Receipt);
  await mount();
  await send("try this");
  await flush();
  expect(shown()).toEqual(["failed:try this"]);
  expect(root.querySelector(".pending-cap")!.textContent).toContain("conversation is busy");
  expect(buttons()).toEqual(["Retry", "Edit", "Remove"]);
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w9" } as Receipt);
  await act(() => (root.querySelectorAll(".pending-msgs button")[0] as HTMLButtonElement).click());
  await flush();
  expect(posted.map((p) => `${p.id}:${p.text}`)).toEqual(["req-1:try this", "req-2:try this"]);
  expect(shown()).toEqual(["sending:try this"]);
  // Edit moves a failed message back into the composer.
  answer = () => Promise.reject({ code: "invalid_request", message: "too long", retryable: false });
  await send("second");
  await flush();
  expect(shown()).toEqual(["sending:try this", "failed:second"]);
  await act(() => (Array.from(root.querySelectorAll(".pending-msgs button")).find((b) => b.textContent === "Edit") as HTMLButtonElement).click());
  expect(area().value).toBe("second");
  expect(shown()).toEqual(["sending:try this"]);
});

test("an unknown outcome offers Check status, Send again and Dismiss on its bubble", async () => {
  let status: Receipt["status"] = "pending";
  answer = (id) => Promise.resolve({ request_id: id, status } as Receipt);
  await mount();
  await send("ship it");
  await flush();
  expect(shown()).toEqual(["unknown:ship it"]);
  expect(buttons()).toEqual(["Check status", "Send again", "Dismiss — the message may still run"]);
  status = "accepted";
  await act(() => (root.querySelectorAll(".pending-msgs button")[1] as HTMLButtonElement).click());
  await flush();
  expect(new Set(posted.map((p) => p.id))).toEqual(new Set(["req-1"]));
  expect(shown()).toEqual(["sending:ship it"]);
  expect(receipts.pendingFor(c, "c1")).toBe(undefined);
});

test("a request whose work already finished (a duplicate) leaves no bubble once no run is active", async () => {
  running.value = { default: [] };
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", duplicate: true, work_id: "w1", work_status: "completed" } as Receipt);
  await mount();
  await send("done before");
  await flush();
  expect(shown()).toEqual([]);
});

test("a pending request from a previous session shows as an unknown bubble on mount", async () => {
  const before = receipts.create(() => "req-old", () => Promise.resolve(), { storage: localStorage, profileId: "default" });
  receipts.setDraft(before, "c1", "left over");
  await receipts.send(before, "c1", "follow_up", (id) => Promise.resolve({ request_id: id, status: "pending" } as Receipt));
  await mount(receipts.create(() => "req-new", () => Promise.resolve(), { storage: localStorage, profileId: "default" }));
  expect(shown()).toEqual(["unknown:left over"]);
  expect(buttons()[0]).toBe("Check status");
  // An older identical row in history does not confirm a restored request.
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "left over")]));
  await flush();
  expect(shown()).toEqual(["unknown:left over"]);
});

test("Retry resends the failed snapshot with its attachments under a new id and leaves the draft alone", async () => {
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "busy" } as Receipt);
  ready = ["img-1"];
  await mount();
  await send("A");
  await flush();
  expect(shown()).toEqual(["failed:A"]);
  ready = ["img-2"];
  await act(() => {
    area().value = "unsent B";
    area().dispatchEvent(new Event("input", { bubbles: true }));
  });
  answer = () => new Promise(() => {});
  await act(() => (root.querySelectorAll(".pending-msgs button")[0] as HTMLButtonElement).click());
  await flush();
  expect(posted).toEqual([
    { id: "req-1", text: "A", attachments: ["img-1"] },
    { id: "req-2", text: "A", attachments: ["img-1"] },
  ]);
  expect(area().value).toBe("unsent B");
  expect(receipts.draft(c, "c1")).toBe("unsent B");
  expect(shown()).toEqual(["sending:A"]);
});

test("Retry while another send is in flight keeps the failed bubble and posts nothing", async () => {
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "busy" } as Receipt);
  await mount();
  await send("A");
  await flush();
  answer = () => new Promise(() => {});
  await send("B");
  await act(() => (root.querySelectorAll(".pending-msgs button")[0] as HTMLButtonElement).click());
  await flush();
  expect(posted.map((p) => p.text)).toEqual(["A", "B"]);
  expect(shown()).toEqual(["failed:A", "sending:B"]);
});

test("a message sent before the transcript loaded is never confirmed by a row", async () => {
  transcript("default", "c1").loaded.value = false;
  await mount();
  await send("hello");
  await flush();
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "hello")]));
  await flush();
  expect(shown()).toEqual(["sending:hello"]);
});

test("a late receipt neither revives a confirmed send nor lets a claimed row confirm the next", async () => {
  const late: ((e: unknown) => void)[] = [];
  answer = (id) => (id === "req-1" ? Promise.resolve({ request_id: id, status: "accepted", work_id: "w1" } as Receipt) : new Promise((_, fail) => late.push(fail)));
  await mount();
  await send("again");
  await flush();
  await send("again");
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "again")]));
  await flush();
  expect(shown()).toEqual(["sending:again"]);
  late[0]({ code: "unavailable", message: "connection lost", retryable: true });
  await flush();
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "again")]));
  await flush();
  expect(shown()).toEqual(["unknown:again"]);
});
