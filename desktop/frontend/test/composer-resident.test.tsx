// Resident composer: Off and Stopping are read-only, On sends are fenced to the
// Resident epoch and steer a run like an ordinary chat, and a pending message keeps the epoch it was sent in.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test } from "vitest";
import type { Conversation, ConversationResident, Receipt } from "../src/bridge/types";
import { Composer } from "../src/composer/composer";
import { outbox } from "../src/composer/outbox";
import * as receipts from "../src/composer/receipts";
import { replyRequest } from "../src/composer/reply";
import { running } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, transcript } from "../src/state/transcript";
import { PendingMessages } from "../src/transcript/pending";
import { workData } from "../src/work/state";

const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));
home.value = { home: "/h" } as never;
connection.value = "connected";

const resident = (mode: ConversationResident["mode"], epoch: number): Conversation => ({
  id: "r1",
  title: "Resident",
  origin: "local",
  writable: mode === "on",
  model: { provider: "p", model: "m" },
  active: false,
  resident: { mode, epoch, local_reply: { message_id: 0, action_seq: 0 } },
});

let root: HTMLElement;
let posted: string[];
/** The reply link of each post. */
let links: string[];
let answer: (id: string, epoch: number) => Promise<Receipt>;
let lookup: receipts.LookupFn;
let c: receipts.Composer;

async function show(conversation: Conversation, capabilities: string[] = []) {
  const submit: receipts.SubmitFn = (id, _conv, text, mode, _attachments, epoch, replyTo) => (posted.push(`${id}:${text}:${mode}:${epoch}`), links.push(replyTo), answer(id, epoch));
  await act(() =>
    render(
      h("div", null, h(PendingMessages, { profileId: "default", conversation }), h(Composer, { profileId: "default", conversation, composer: c, capabilities, submit, lookup: (id) => lookup(id) })),
      root,
    ),
  );
}

beforeEach(() => {
  localStorage.clear();
  root = document.createElement("div");
  document.body.appendChild(root);
  posted = [];
  links = [];
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}` } as Receipt);
  lookup = () => Promise.reject({ code: "not_found", message: "no receipt for request", retryable: false });
  outbox.value = {};
  running.value = { default: ["r1"] };
  let n = 0;
  c = receipts.create(() => `req-${++n}`, () => Promise.resolve());
  const store = transcript("default", "r1");
  store.items.value = [];
  store.loaded.value = true;
  workData(profileStore("default")).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: true, error: "", fetchedAt: 0 };
});
afterEach(() => {
  render(null, root);
  root.remove();
});

const area = () => root.querySelector("textarea");
const shown = () => Array.from(root.querySelectorAll(".pending-msgs .item"), (e) => `${e.getAttribute("data-pending")}:${e.querySelector(".bubble")!.textContent}`);
const click = (label: string) => act(() => (Array.from(root.querySelectorAll(".pending-msgs button")).find((b) => b.textContent === label) as HTMLButtonElement).click());
const flush = () => act(() => new Promise((r) => setTimeout(r, 0)));
async function send(text: string) {
  await act(() => {
    area()!.value = text;
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => void area()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
}

test("Off and Stopping show a read-only line instead of the composer", async () => {
  await show(resident("stopping", 1));
  expect(area()).toBeNull();
  expect(root.querySelector(".composer-readonly")!.textContent).toBe("Resident is stopping · read-only");
  await show(resident("off", 1));
  expect(root.querySelector(".composer-readonly")!.textContent).toBe("Resident is off · read-only");
  await show(resident("on", 2));
  expect(area()).not.toBeNull();
  // Even if the list still says writable, a Resident that is not On is read-only.
  await show({ ...resident("off", 1), writable: true });
  expect(area()).toBeNull();
});

test("an On Resident steers a run by default and queues on request, stamped with its epoch", async () => {
  await show(resident("on", 4));
  expect(root.querySelector(".send")!.textContent).toBe("Steer");
  await send("hello");
  await flush();
  await act(() => {
    area()!.value = "later";
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => void area()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, shiftKey: true, bubbles: true, cancelable: true })));
  await flush();
  expect(posted).toEqual(["req-1:hello:steer:4", "req-2:later:follow_up:4"]);
});

test("a pending message keeps its epoch across Off and On; only an explicit resend takes the new epoch", async () => {
  answer = () => Promise.reject({ code: "unavailable", message: "offline", retryable: true });
  await show(resident("on", 1));
  await send("are you there");
  await flush();
  expect(shown()).toEqual(["unknown:are you there"]);
  await show(resident("off", 1));
  expect(shown()).toEqual(["unknown:are you there"]);
  await show(resident("on", 2));
  // Send again re-posts the same request in its own epoch; the host refuses it there.
  answer = (id, epoch) => Promise.resolve({ request_id: id, status: epoch === 2 ? "accepted" : "rejected", detail: "resident is off", work_id: `w-${id}` } as Receipt);
  await click("Send again");
  await flush();
  expect(shown()).toEqual(["failed:are you there"]);
  await click("Retry");
  await flush();
  expect(posted).toEqual(["req-1:are you there:steer:1", "req-1:are you there:steer:1", "req-2:are you there:steer:2"]);
  expect(shown()).toEqual(["sending:are you there"]);
});

test("the same text in a new epoch is a new request", async () => {
  const submit: receipts.SubmitFn = (id) => (posted.push(id), Promise.reject({ code: "unavailable", message: "offline", retryable: true }));
  await receipts.send(c, "r1", "follow_up", submit, "hi", false, 1);
  await receipts.send(c, "r1", "follow_up", submit, "hi", false, 1);
  await receipts.send(c, "r1", "follow_up", submit, "hi", false, 2);
  expect(posted).toEqual(["req-1", "req-1", "req-2"]);
  expect(receipts.pendingFor(c, "r1")).toEqual({ requestID: "req-2", text: "hi", mode: "follow_up", attachments: [], epoch: 2 });
});

const chip = () => root.querySelector(".composer-reply");
const quoted = (text: string, audience: "local" | "slack" = "local") =>
  act(() => {
    replyRequest.value = { profileId: "default", conversationId: "r1", reply: { key: "a:7", text, audience } };
  });

test("a reply quote is chosen from Chat, kept with the draft, cancelled with ×, and a Slack message gets a local reply", async () => {
  const storage = { getItem: (k: string) => localStorage.getItem(k), setItem: (k: string, v: string) => localStorage.setItem(k, v), removeItem: (k: string) => localStorage.removeItem(k) };
  c = receipts.create(() => "req-x", () => Promise.resolve(), { storage, profileId: "default" });
  await show(resident("on", 1));
  expect(chip()).toBeNull();
  await quoted("The draft is in notes.", "slack");
  expect(replyRequest.value).toBeNull();
  expect(chip()!.querySelector(".composer-reply-text")!.textContent).toBe("The draft is in notes.");
  expect(chip()!.querySelector(".composer-reply-note")!.textContent).toBe("Local reply · not sent to Slack");
  // Persisted with the draft per conversation: a composer read from storage has it.
  const reloaded = receipts.create(() => "req-y", () => Promise.resolve(), { storage, profileId: "default" });
  expect(receipts.replyFor(reloaded, "r1")).toEqual({ key: "a:7", text: "The draft is in notes.", audience: "slack" });
  expect(receipts.replyFor(reloaded, "r2")).toBeUndefined();
  await act(() => (chip()!.querySelector('[aria-label="Cancel reply"]') as HTMLElement).click());
  expect(chip()).toBeNull();
  expect(localStorage.getItem("stead.composer.v1/default/r1")).toBeNull();
  await quoted("Local one.");
  expect(chip()!.querySelector(".composer-reply-note")).toBeNull();
});

test("a reply is sent with its link, shows on the pending message, and Retry and Edit carry it", async () => {
  running.value = {};
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "offline" } as Receipt);
  await show(resident("on", 1));
  await quoted("Two open questions are at the top.");
  await send("Go with the second option.");
  await flush();
  expect(posted).toEqual(["req-1:Go with the second option.:follow_up:1"]);
  expect(links).toEqual(["a:7"]);
  expect(chip()).toBeNull();
  const bubble = root.querySelector(".pending-msgs .item")!;
  expect(bubble.querySelector(".chat-quote")!.textContent).toBe("Two open questions are at the top.");
  await click("Retry");
  await flush();
  expect(posted.at(-1)).toBe("req-1:Go with the second option.:follow_up:1");
  expect(links).toEqual(["a:7", "a:7"]);
  await click("Edit");
  expect(area()!.value).toBe("Go with the second option.");
  expect(chip()!.querySelector(".composer-reply-text")!.textContent).toBe("Two open questions are at the top.");
  // Accepted now: the draft and its quote go.
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: `w-${id}` } as Receipt);
  await act(() => void area()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
  await flush();
  expect(links).toEqual(["a:7", "a:7", "a:7"]);
  expect(chip()).toBeNull();
  expect(receipts.replyFor(c, "r1")).toBeUndefined();
});

test("a retried snapshot keeps its reply link; another quote is a new request", async () => {
  const submit: receipts.SubmitFn = (id, _c, _t, _m, _a, _e, replyTo) => (posted.push(`${id}:${replyTo}`), Promise.reject({ code: "unavailable", message: "offline", retryable: true }));
  for (let i = 0; i < 2; i++) {
    receipts.setReply(c, "r1", { key: "f:9", text: "Done.", audience: "local" });
    await receipts.send(c, "r1", "follow_up", submit, "ok", false, 1);
  }
  await receipts.retry(c, "r1", receipts.pendingFor(c, "r1")!.requestID, submit);
  receipts.setReply(c, "r1", { key: "a:3", text: "Later.", audience: "local" });
  await receipts.send(c, "r1", "follow_up", submit, "ok", false, 1);
  expect(posted).toEqual(["req-1:f:9", "req-1:f:9", "req-1:f:9", "req-2:a:3"]);
  expect(receipts.pendingFor(c, "r1")!.replyTo).toEqual({ key: "a:3", text: "Later.", audience: "local" });
});

test("without an epoch or input.reply_to a draft quote is neither shown, sent nor put on the pending message", async () => {
  running.value = {};
  answer = never;
  receipts.setReply(c, "r1", { key: "f:9", text: "Done.", audience: "local" });
  await show({ ...resident("on", 1), resident: undefined });
  expect(chip()).toBeNull();
  await send("plain");
  await flush();
  expect(links).toEqual([""]);
  expect(receipts.pendingFor(c, "r1")!.replyTo).toBeUndefined();
  expect(shown()).toEqual(["sending:plain"]);
  expect(root.querySelector(".pending-msgs .chat-quote")).toBeNull();
});

test("Edit does not merge a failed message into a draft that replies to another message", async () => {
  running.value = {};
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "offline" } as Receipt);
  await show(resident("on", 1));
  await quoted("First answer.");
  await send("About the first.");
  await flush();
  await act(() => {
    area()!.value = "Unrelated draft";
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await click("Edit");
  expect([area()!.value, chip(), shown()]).toEqual(["Unrelated draft", null, ["failed:About the first."]]);
  expect(root.querySelector(".composer-hint.error")!.textContent).toBe("The draft replies to another message; send or clear it first.");
  await act(() => {
    area()!.value = "";
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await click("Edit");
  expect([area()!.value, chip()!.querySelector(".composer-reply-text")!.textContent, shown()]).toEqual(["About the first.", "First answer.", []]);
});

test("an ordinary conversation whose daemon has input.reply_to sends its quote without an epoch", async () => {
  running.value = {};
  answer = never;
  const ordinary = { ...resident("on", 1), resident: undefined };
  await show(ordinary, ["input.reply_to"]);
  await act(() => void (replyRequest.value = { profileId: "default", conversationId: "r1", reply: { key: "m:12", text: "Plan B is cheaper.", audience: "local" } }));
  expect(chip()!.querySelector(".composer-reply-text")!.textContent).toBe("Plan B is cheaper.");
  expect(chip()!.querySelector(".composer-reply-note")).toBeNull();
  await send("Take it.");
  await flush();
  expect(posted).toEqual(["req-1:Take it.:follow_up:0"]);
  expect(links).toEqual(["m:12"]);
  expect(receipts.pendingFor(c, "r1")!.replyTo).toEqual({ key: "m:12", text: "Plan B is cheaper.", audience: "local" });
  expect(root.querySelector(".pending-msgs .chat-quote")!.textContent).toBe("Plan B is cheaper.");
  expect(chip()).toBeNull();
});

test("Retry of a message refused in an earlier epoch is a new request in the current one", async () => {
  running.value = {};
  answer = (id) => Promise.resolve({ request_id: id, status: "rejected", detail: "resident is off" } as Receipt);
  await show(resident("on", 1));
  await send("A");
  await flush();
  await click("Retry");
  await flush();
  await show(resident("off", 1));
  await click("Edit"); // no field: the message stays
  expect(shown()).toEqual(["failed:A"]);
  await show(resident("on", 2));
  await click("Retry");
  await flush();
  expect(posted).toEqual(["req-1:A:follow_up:1", "req-1:A:follow_up:1", "req-2:A:follow_up:2"]);
  expect(shown()).toEqual(["failed:A"]);
});

test("a message of an earlier epoch moves to the current one only after its refusal is certain, and only by Retry", async () => {
  running.value = {};
  const refuse = (id: string) => Promise.resolve({ request_id: id, status: "rejected", detail: "no" } as Receipt);
  answer = refuse;
  await show(resident("on", 1));
  await send("A");
  await flush();
  await show(resident("on", 2));
  // The host does not answer: nothing is posted, and Send again stays in the epoch of the message.
  lookup = () => Promise.reject({ code: "unavailable", message: "offline", retryable: true });
  await click("Retry");
  await flush();
  expect(shown()).toEqual(["unknown:A"]);
  await click("Send again");
  await flush();
  expect(posted).toEqual(["req-1:A:follow_up:1", "req-1:A:follow_up:1"]);
  expect(shown()).toEqual(["failed:A"]);
  // It was admitted there after all, from another tab whose answer got lost.
  lookup = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w1", work_status: "completed" } as Receipt);
  await click("Retry");
  await flush();
  expect(posted).toHaveLength(2);
  expect(shown()).toEqual([]);
  expect(receipts.messages(c, "r1")).toEqual([]);
});

test("Retry in a later epoch also sends a goal whose refusal the host repeats, and nothing while commands are paused", async () => {
  running.value = {};
  let refuse!: () => void;
  answer = (id) => new Promise((ok) => (refuse = () => ok({ request_id: id, status: "rejected", detail: "no" } as Receipt)));
  await show(resident("on", 1), ["goal"]);
  await send("/goal A");
  await act(() => {
    area()!.value = "a draft";
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  refuse();
  await flush();
  // Refused next to a draft it stays a message.
  expect(shown()).toEqual(["failed:A"]);
  await act(() => {
    area()!.value = "";
    area()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await show(resident("on", 2), ["goal"]);
  let tell!: () => void;
  lookup = (id) => new Promise((ok) => (tell = () => ok({ request_id: id, status: "rejected", detail: "no" } as Receipt)));
  await click("Retry");
  connection.value = "reconnecting";
  tell();
  await flush();
  connection.value = "connected";
  expect(posted).toEqual(["req-1:A:follow_up:1"]);
  expect(shown()).toEqual(["failed:A"]);
  answer = (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w2" } as Receipt);
  await click("Retry");
  tell();
  await flush();
  expect(posted).toEqual(["req-1:A:follow_up:1", "req-2:A:follow_up:2"]);
  expect(area()!.value).toBe("");
});
