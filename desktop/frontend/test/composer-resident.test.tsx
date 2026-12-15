// Resident composer: Off and Stopping are read-only, On sends are fenced to the
// Resident epoch and steer a run like an ordinary chat, and a pending message keeps the epoch it was sent in.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test } from "vitest";
import type { Conversation, ConversationResident, Receipt } from "../src/bridge/types";
import { Composer } from "../src/composer/composer";
import { outbox } from "../src/composer/outbox";
import * as receipts from "../src/composer/receipts";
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
let answer: (id: string, epoch: number) => Promise<Receipt>;
let c: receipts.Composer;

async function show(conversation: Conversation) {
  const submit: receipts.SubmitFn = (id, _conv, text, mode, _attachments, epoch) => (posted.push(`${id}:${text}:${mode}:${epoch}`), answer(id, epoch));
  await act(() =>
    render(
      h("div", null, h(PendingMessages, { profileId: "default", conversation }), h(Composer, { profileId: "default", conversation, composer: c, capabilities: [], submit })),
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
  receipts.setDraft(c, "r1", "hi");
  await receipts.send(c, "r1", "follow_up", submit, undefined, false, 1);
  await receipts.send(c, "r1", "follow_up", submit, undefined, false, 1);
  await receipts.send(c, "r1", "follow_up", submit, undefined, false, 2);
  expect(posted).toEqual(["req-1", "req-1", "req-2"]);
  expect(receipts.pendingFor(c, "r1")).toEqual({ requestID: "req-2", text: "hi", mode: "follow_up", attachments: [], epoch: 2 });
});
