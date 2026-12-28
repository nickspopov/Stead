// Pending owner messages at the transcript tail (composer/outbox.ts, transcript/pending.tsx):
// send → pending → confirmed by the history row, queued order, failures; the composer keeps its shape.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test } from "vitest";
import type { Conversation, Receipt } from "../src/bridge/types";
import { Composer } from "../src/composer/composer";
import { bubbles, inHistory, outbox, reconcile, type Sent } from "../src/composer/outbox";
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

const owner = (id: number, text: string, ids: { work_id?: string; request_id?: string } = {}): Item => ({
  kind: "row",
  key: `m${id}`,
  order: id,
  row: { id, kind: "user", text: { text, bytes: text.length }, source: { kind: "owner", ...ids } },
});
const queued = (work_id: string, text: string, mode = "follow_up"): QueueItem => ({ work_id, mode, preview: { text, bytes: text.length }, created_at: "" });
/** fromOwner is a queued item that the host proved to be an owner message. */
const fromOwner = (work_id: string, text: string, mode?: string): QueueItem => ({ ...queued(work_id, text, mode), owner: true });
const sent = (requestID: string, text: string, more: Partial<Sent> = {}): Sent => ({ requestID, text, mode: "follow_up", attachments: [], state: "accepted", ...more });

const pend = (list: readonly Sent[], items: readonly Item[], queue: readonly QueueItem[], running: boolean) => reconcile(list, inHistory(items), queue, running).pending;

test("a row with the message's request id or work id confirms it; a row with the same text does not", () => {
  const list = [sent("r1", "hello", { state: "sending" }), sent("r2", "hello", { workID: "w2" })];
  expect(pend(list, [owner(11, "hello")], [list[1]].map((s) => queued(s.workID!, s.text)), true)).toEqual([list[0], { ...list[1], queued: true }]);
  expect(reconcile(list, inHistory([owner(11, "hello", { request_id: "r1" })]), [], true).confirmed).toEqual([list[0]]);
  expect(pend(list, [owner(11, "hello", { request_id: "r1" }), owner(12, "hello", { work_id: "w2" })], [], true)).toEqual([]);
});

test("an unknown or failed message is confirmed only by its own request id", () => {
  const list = [sent("r1", "x", { state: "unknown" }), sent("r2", "x", { state: "failed", error: "no" })];
  expect(pend(list, [owner(11, "x", { request_id: "other" })], [], false)).toBe(list);
  expect(pend(list, [owner(11, "x", { request_id: "r1" })], [], false)).toEqual([list[1]]);
});

test("queued work shows in queue order, merged with its local message, then messages not admitted", () => {
  const list = [sent("r1", "first local", { workID: "w2" }), sent("r2", "rejected", { state: "failed", error: "no" }), sent("r3", "on its way", { state: "sending" })];
  const queue = [fromOwner("w1", "from the phone"), fromOwner("w2", "first loc", "steer")];
  expect(bubbles(list, queue, inHistory([])).map((b) => [b.key, b.text, b.state, b.mode])).toEqual([
    ["w1", "from the phone", "queued", "follow_up"],
    ["r1", "first local", "queued", "steer"],
    ["r2", "rejected", "failed", "follow_up"],
    ["r3", "on its way", "sending", "follow_up"],
  ]);
});

test("a queue item whose work id is in history is not shown, even with no local message", () => {
  const queue = [fromOwner("w1", "from the TUI", "steer"), fromOwner("w2", "next")];
  expect(bubbles([], queue, inHistory([owner(11, "from the TUI", { work_id: "w1" })])).map((b) => b.key)).toEqual(["w2"]);
});

test("a local message in the queue of a host that does not tell owners shows; other work of that host does not", () => {
  const list = [sent("r1", "mine", { workID: "w2" })];
  const queue = [queued("w1", "[job nightly]"), queued("w2", "mine")];
  expect(bubbles(list, queue, inHistory([])).map((b) => [b.key, b.text, b.state])).toEqual([["r1", "mine", "queued"]]);
});

test("admitted work out of the queue with no row is verified once per state, never dropped by reconcile", () => {
  const list = [sent("r1", "later", { workID: "w1" })];
  const seen = pend(list, [], [queued("w1", "later")], true);
  expect(seen).toEqual([{ ...list[0], queued: true }]);
  // Left the queue: started or cancelled, unknown until the row or the work status says.
  const left = reconcile(seen, inHistory([]), [], true);
  expect(left.pending).toEqual([{ ...seen[0], verified: "true|true" }]);
  expect(left.verify).toEqual(left.pending);
  expect(reconcile(left.pending, inHistory([]), [], true)).toEqual({ pending: left.pending, confirmed: [], verify: [] });
  // The run ended without its row: verified again.
  expect(reconcile(left.pending, inHistory([]), [], false).verify).toEqual([{ ...seen[0], verified: "true|false" }]);
  // A failed or unknown message is never verified or dropped by the queue.
  const kept = [sent("r2", "x", { state: "failed" }), sent("r3", "y", { state: "unknown" })];
  expect(reconcile(kept, inHistory([]), [], false)).toEqual({ pending: kept, confirmed: [], verify: [] });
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
  store.olderMore.value = false;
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
  // The run takes it: it leaves the queue before its row arrives; the bubble stays until the row, with no duplicate.
  await act(() => void (workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: {} }));
  await flush();
  expect(shown()).toEqual(["sending:ship it"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "ship it", { work_id: "w1", request_id: "req-1" })]));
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
  expect(posted.map((p) => `${p.id}:${p.text}`)).toEqual(["req-1:try this", "req-1:try this"]);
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

test("Retry posts the refused request again with its attachments and leaves the draft alone", async () => {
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
    { id: "req-1", text: "A", attachments: ["img-1"] },
  ]);
  expect(area().value).toBe("unsent B");
  expect(receipts.draft(c, "c1")).toBe("unsent B");
  expect(shown()).toEqual(["sending:A"]);
  // The row of the resent request confirms it before its receipt arrives.
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "A", { request_id: "req-1", work_id: "w-req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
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
  expect(root.querySelector(".composer-hint.error")!.textContent).toBe(receipts.busyText);
  expect(shown()).toEqual(["failed:A", "sending:B"]);
});

test("a message sent before the transcript loaded is confirmed by its own row once it loads, not by an identical older one", async () => {
  transcript("default", "c1").loaded.value = false;
  transcript("default", "c1").items.value = [];
  await mount();
  await send("hello");
  await flush();
  await act(() => void (workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: { c1: [queued("w-req-1", "hello", "steer")] } }));
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "hello")]));
  await flush();
  expect(shown()).toEqual(["queued:hello"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "hello"), owner(6, "hello", { work_id: "w-req-1", request_id: "req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
});

test("a late receipt does not revive a confirmed send, and a row confirms only its own request", async () => {
  const late: ((e: unknown) => void)[] = [];
  answer = (id) => (id === "req-1" ? Promise.resolve({ request_id: id, status: "accepted", work_id: "w1" } as Receipt) : new Promise((_, fail) => late.push(fail)));
  await mount();
  await send("again");
  await flush();
  await send("again");
  const confirmed = [owner(5, "earlier"), owner(6, "again", { work_id: "w1", request_id: "req-1" })];
  await act(() => void (transcript("default", "c1").items.value = confirmed));
  await flush();
  expect(shown()).toEqual(["sending:again"]);
  late[0]({ code: "unavailable", message: "connection lost", retryable: true });
  await flush();
  await act(() => void (transcript("default", "c1").items.value = [...confirmed]));
  await flush();
  expect(shown()).toEqual(["unknown:again"]);
});

test("a steer confirmed by its history row leaves no bubble while the queue snapshot still lists it", async () => {
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w1" } as Receipt);
  await mount();
  await send("steer now");
  await flush();
  const lagging = { ...workData(profileStore("default")).value, queues: { c1: [queued("w1", "steer now", "steer")] } };
  await act(() => void (workData(profileStore("default")).value = lagging));
  expect(shown()).toEqual(["queued:steer now"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "steer now", { work_id: "w1", request_id: "req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
});

test("a queued follow-up confirmed by its work id leaves no bubble while the queue snapshot still lists it", async () => {
  running.value = { default: [] };
  await mount();
  await send("next turn");
  await flush();
  const lagging = { ...workData(profileStore("default")).value, queues: { c1: [queued("w-req-1", "next turn")] } };
  await act(() => void (workData(profileStore("default")).value = lagging));
  expect(shown()).toEqual(["queued:next turn"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "next turn", { work_id: "w-req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
  expect(outbox.value).toEqual({});
});

test("leaving the queue keeps the bubble while the work runs; a verified cancel removes it", async () => {
  let status = "running";
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}`, work_status: status } as Receipt);
  await mount();
  await send("one");
  await flush();
  const queue = (...items: QueueItem[]) => act(() => void (workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: { c1: items } }));
  await queue(queued("w-req-1", "one"));
  await queue();
  await flush();
  expect(shown()).toEqual(["sending:one"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "one", { work_id: "w-req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
  status = "pending";
  await send("two");
  await flush();
  await queue(queued("w-req-2", "two"));
  expect(shown()).toEqual(["queued:two"]);
  status = "cancelled";
  await queue();
  await flush();
  expect(shown()).toEqual([]);
  expect(outbox.value).toEqual({});
});

test("a request confirmed by its row is settled: the same text sent again gets a fresh request id", async () => {
  answer = (id) => Promise.resolve({ request_id: id, status: "pending" } as Receipt);
  await mount();
  await send("same");
  await flush();
  expect(shown()).toEqual(["unknown:same"]);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, "same", { request_id: "req-1" })]));
  await flush();
  expect(shown()).toEqual([]);
  expect(receipts.pendingFor(c, "c1")).toBe(undefined);
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}` } as Receipt);
  await send("same");
  await flush();
  // req-1 was re-posted while its receipt stayed pending; the new send is req-2.
  expect([...new Set(posted.map((p) => p.id))]).toEqual(["req-1", "req-2"]);
  expect(shown()).toEqual(["sending:same"]);
});

/** reload is a new page on the same storage: nothing in memory is left. */
let page = 0;
async function reload() {
  await act(() => render(null, root));
  outbox.value = {};
  let n = 0;
  const p = ++page;
  await mount(receipts.create(() => `p${p}-${++n}`, () => Promise.resolve(), { storage: localStorage, profileId: "default", attachments: () => ready }));
}
const press = async (label: string, nth = 0) => {
  await act(() => Array.from(root.querySelectorAll<HTMLButtonElement>(".pending-msgs button")).filter((b) => (b.getAttribute("aria-label") ?? b.textContent) === label)[nth].click());
  await flush();
};
const offline = () => Promise.reject({ code: "unavailable", message: "offline", retryable: true });
const refusal = () => Promise.reject({ code: "invalid_request", message: "too long", retryable: false });

test("an unconfirmed message survives a later one and a reload; each keeps its own request", async () => {
  await reload();
  answer = offline;
  ready = ["img-1"];
  await send("A");
  await flush();
  ready = [];
  await send("B");
  await flush();
  expect(shown()).toEqual(["unknown:A", "unknown:B"]);
  expect(buttons().filter((b) => b === "Send again")).toHaveLength(2);
  const [a, b] = posted;
  await reload();
  expect(shown()).toEqual(["unknown:A", "unknown:B"]);
  expect(posted).toEqual([a, b]); // a reload posts nothing
  await press("Send again");
  expect(posted.slice(2)).toEqual([a]);
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}`, work_status: "completed" } as Receipt);
  await press("Check status", 1);
  expect(shown()).toEqual(["unknown:A"]);
  await reload();
  expect(shown()).toEqual(["unknown:A"]);
  await press("Dismiss — the message may still run");
  await reload();
  expect(shown()).toEqual([]);
  expect(localStorage.getItem("stead.composer.v1/default/c1")).toBeNull();
});

test("a refused message survives a reload with its reason; Retry repeats its request, Edit and Remove end it", async () => {
  await reload();
  answer = refusal;
  await send("one");
  await flush();
  await send("two");
  await flush();
  await reload();
  expect(shown()).toEqual(["failed:one", "failed:two"]);
  expect(root.querySelector(".pending-cap")!.textContent).toContain("Not sent: too long");
  const before = posted.length;
  answer = offline;
  await press("Retry");
  expect(posted.slice(before).map((p) => p.text)).toEqual(["one"]);
  expect(posted[before]).toEqual(posted[0]);
  await reload();
  expect(shown()).toEqual(["unknown:one", "failed:two"]);
  await press("Edit");
  expect(area().value).toBe("two");
  await reload();
  expect(area().value).toBe("two");
  expect(shown()).toEqual(["unknown:one"]);
  answer = refusal;
  await press("Send again");
  await press("Remove");
  await reload();
  expect(shown()).toEqual([]);
});

test("an accepted message keeps its whole text after a reload until its row is there or its work is settled", async () => {
  const text = "a long text ".repeat(60).trim();
  let status = "pending";
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}`, work_status: status } as Receipt);
  await reload();
  await send(text);
  await flush();
  await send("second");
  await flush();
  await reload();
  await flush();
  expect(shown()).toEqual([`sending:${text}`, "sending:second"]);
  const [first, second] = posted;
  expect(posted).toHaveLength(2);
  await act(() => void (transcript("default", "c1").items.value = [owner(5, "earlier"), owner(6, text, { request_id: first.id })]));
  await flush();
  expect(receipts.messages(c, "c1").map((m) => m.requestID)).toEqual([second.id]);
  // It runs, or the host is not sure yet: no row, so it stays. Behind rows not read, it is not shown as on its way.
  for (status of ["running", "receipt_unknown"]) {
    await reload();
    await flush();
    expect(shown()).toEqual(["sending:second"]);
    await act(() => void (transcript("default", "c1").olderMore.value = true));
    expect(shown()).toEqual(status === "running" ? [] : ["sending:second"]);
    expect(receipts.messages(c, "c1")).toHaveLength(1);
    await act(() => void (transcript("default", "c1").olderMore.value = false));
  }
  status = "completed";
  await reload();
  await flush();
  expect(shown()).toEqual([]);
  expect(localStorage.getItem("stead.composer.v1/default/c1")).toBeNull();
});

test("a message removed in another tab is not sent again here, and its text stays on the page", async () => {
  await reload();
  answer = offline;
  await send("A");
  await flush();
  const other = receipts.create(() => "other", () => Promise.resolve(), { storage: localStorage, profileId: "default" });
  receipts.dismiss(other, "c1", posted[0].id);
  await press("Send again");
  expect(posted).toHaveLength(1);
  expect(root.querySelector(".composer-hint.error")!.textContent).toBe(receipts.goneText);
  expect(shown()).toEqual(["unknown:A"]);
});

test("an accepted message the host no longer knows can be sent again; an answer that is only late changes nothing", async () => {
  await reload();
  await send("A");
  await flush();
  answer = offline;
  await reload();
  await flush();
  expect(shown()).toEqual(["sending:A"]);
  answer = () => Promise.reject({ code: "not_found", message: "no receipt for request", retryable: false });
  await reload();
  await flush();
  expect(shown()).toEqual(["unknown:A"]);
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w2" } as Receipt);
  await press("Send again");
  expect(posted.map((p) => p.id)).toEqual([posted[0].id, posted[0].id]);
  expect(shown()).toEqual(["sending:A"]);
});

test("a conversation opened again offers the actions of its messages at once", async () => {
  await reload();
  answer = offline;
  await send("A");
  await flush();
  await act(() => render(null, root));
  await mount(c);
  expect(buttons()).toEqual(["Check status", "Send again", "Dismiss — the message may still run"]);
  await press("Send again");
  expect(posted).toHaveLength(2);
});

test("a message refused here but admitted from another tab is not shown as refused", async () => {
  await reload();
  let fail!: (e: unknown) => void;
  answer = () => new Promise((_, no) => (fail = no));
  await send("A");
  const other = receipts.create(() => "other", () => Promise.resolve(), { storage: localStorage, profileId: "default" });
  await receipts.retry(other, "c1", posted[0].id, (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w1" } as Receipt));
  fail({ code: "invalid_request", message: "no", retryable: false });
  await flush();
  expect(shown()).toEqual(["sending:A"]);
});

test("what a reload restored says nothing of a new attempt; a check tells of an old one", async () => {
  await reload();
  answer = refusal;
  await send("one");
  await flush();
  answer = offline;
  await send("two");
  await flush();
  await reload();
  await act(() => void (transcript("default", "c1").olderMore.value = true));
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}`, work_status: "running" } as Receipt);
  await press("Retry");
  await flush();
  await press("Check status");
  await flush();
  expect(shown()).toEqual(["sending:one"]);
  expect(receipts.messages(c, "c1").map((m) => `${m.text}:${m.state}`)).toEqual(["one:accepted", "two:accepted"]);
});

test("a refusal that comes after another tab has settled or admitted the message brings nothing back", async () => {
  await reload();
  let fail!: (e: unknown) => void;
  answer = () => new Promise((_, no) => (fail = no));
  await send("A");
  const other = receipts.create(() => "other", () => Promise.resolve(), { storage: localStorage, profileId: "default" });
  await receipts.retry(other, "c1", posted[0].id, (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w1", work_status: "completed" } as Receipt));
  fail({ code: "invalid_request", message: "no", retryable: false });
  await flush();
  expect(shown()).toEqual(["unknown:A"]);
  // Admitted there after a refusal here: Edit does not make a second message of it.
  answer = refusal;
  await send("B");
  await flush();
  await receipts.retry(other, "c1", posted[1].id, (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w2" } as Receipt));
  await press("Edit");
  expect(area().value).toBe("");
  expect(receipts.messages(other, "c1")).toMatchObject([{ text: "B", state: "accepted" }]);
});

test("a hidden message shows again as soon as the host is not sure of its work or does not know it", async () => {
  let status = "pending";
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}`, work_status: status } as Receipt);
  await reload();
  await send("A");
  await flush();
  await reload();
  await act(() => void (transcript("default", "c1").olderMore.value = true));
  // Each change of the run asks the host again.
  const turn = async (on: boolean) => (await act(() => void (running.value = { default: on ? ["c1"] : [] })), await flush());
  status = "running";
  await turn(false);
  expect(shown()).toEqual([]);
  status = "receipt_unknown";
  await turn(true);
  expect(shown()).toEqual(["sending:A"]);
  status = "running";
  await turn(false);
  expect(shown()).toEqual([]);
  // An answer that is overtaken by a later one does not hide it again.
  let late!: (r: Receipt) => void;
  answer = () => new Promise((ok) => (late = ok));
  await turn(true);
  answer = () => Promise.reject({ code: "not_found", message: "no receipt for request", retryable: false });
  await turn(false);
  expect(shown()).toEqual(["unknown:A"]);
  late({ request_id: posted[0].id, status: "accepted", work_id: "w", work_status: "running" } as Receipt);
  await flush();
  expect(shown()).toEqual(["unknown:A"]);
  expect(buttons()).toHaveLength(3);
});

test("a duplicate acceptance tells of an old admission, whose row may be older than those read", async () => {
  await reload();
  await act(() => void (transcript("default", "c1").olderMore.value = true));
  answer = offline;
  await send("A");
  await flush();
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", duplicate: true, work_id: "w1", work_status: "running" } as Receipt);
  await press("Send again");
  await flush();
  expect(shown()).toEqual([]);
  expect(receipts.messages(c, "c1")).toMatchObject([{ text: "A", state: "accepted" }]);
});

test("only the answer to the latest question counts, also when the run is as it was at an earlier one", async () => {
  await reload();
  await send("A");
  await flush();
  await act(() => render(null, root));
  outbox.value = {};
  running.value = { default: [] };
  const asked: { ok: (r: Receipt) => void; no: (e: unknown) => void }[] = [];
  answer = () => new Promise((ok, no) => asked.push({ ok, no }));
  await act(() => void (transcript("default", "c1").olderMore.value = true));
  await mount(receipts.create(() => "x", () => Promise.resolve(), { storage: localStorage, profileId: "default" }));
  await flush();
  const turn = async (on: boolean) => (await act(() => void (running.value = { default: on ? ["c1"] : [] })), await flush());
  const says = (work_status: string) => ({ request_id: posted[0].id, status: "accepted", work_id: "w", work_status }) as Receipt;
  const missing = { code: "not_found", message: "no receipt for request", retryable: false };
  await turn(true);
  await turn(false);
  await turn(true);
  await turn(false);
  expect(asked).toHaveLength(5);
  asked[4].ok(says("receipt_unknown"));
  await flush();
  asked[0].ok(says("running"));
  asked[2].no(missing);
  await flush();
  expect(shown()).toEqual(["sending:A"]);
  expect(receipts.messages(c, "c1")).toMatchObject([{ state: "accepted" }]);
});

test.each([
  ["ordinary", conv],
  ["Resident", { ...conv, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } } as Conversation],
])("only owner messages of the queue show in the %s transcript, also those from another device", async (_name, conversation) => {
  const items: QueueItem[] = [
    queued("w-watch", ""),
    queued("w-agent", "[agent-message from child:worker]\n\nhalf done", "steer"),
    fromOwner("w-text", "from the phone"),
    queued("w-completion", "[subagent-done worker]\n\nall done", "steer"),
    fromOwner("w-files", ""),
    { ...fromOwner("w-goal", "ship the release"), goal: true },
  ];
  const originalIDs = items.map((item) => item.work_id);
  workData(profileStore("default")).value = { ...workData(profileStore("default")).value, queues: { c1: items } };
  await act(() => render(h(PendingMessages, { profileId: "default", conversation }), root));
  expect(shown()).toEqual(["queued:from the phone", "queued:Attachments", "queued:ship the release"]);
  expect(buttons()).toEqual(Array(3).fill("Cancel queued input…"));
  // Now and the cancel sheet read the whole queue.
  expect(workData(profileStore("default")).value.queues.c1.map((item) => item.work_id)).toEqual(originalIDs);
});
