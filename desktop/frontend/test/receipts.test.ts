// FE-5 done-checks: receipts and drafts (spec §3.2 Receipts, Drafts).
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import type { Conversation, InputMode, Receipt } from "../src/bridge/types";
import { Composer, type ComposerProps } from "../src/composer/composer";
import * as receipts from "../src/composer/receipts";
import { connection, home } from "../src/state/profile";

// A connected home: submissions are paused otherwise (composer-pause.test.tsx).
home.value = { home: "/h" } as never;
connection.value = "connected";

function conversationFixture(active: boolean): Conversation {
  return { id: "c1", title: "t", origin: "local", writable: true, model: { provider: "p", model: "m" }, active, cwd: "/tmp/work" };
}

interface Sent {
  id: string;
  text: string;
  mode: InputMode;
}

async function mount(opts: { active?: boolean; capabilities?: string[]; answer?: (s: Sent) => Promise<Receipt>; composer?: receipts.Composer; extra?: Partial<ComposerProps> } = {}) {
  let n = 0;
  const composer = opts.composer ?? receipts.create(() => "req-" + ++n, () => Promise.resolve());
  const sent: Sent[] = [];
  const answer = opts.answer ?? ((s: Sent) => Promise.resolve({ request_id: s.id, status: "accepted" } as Receipt));
  const root = document.createElement("div");
  document.body.appendChild(root);
  await act(() => {
    render(
      h(Composer, {
        profileId: "default",
        conversation: conversationFixture(!!opts.active),
        composer,
        capabilities: opts.capabilities ?? [],
        submit: (id, _conv, text, mode) => {
          const s = { id, text, mode };
          sent.push(s);
          return answer(s);
        },
        ...opts.extra,
      }),
      root,
    );
  });
  const area = root.querySelector("textarea")!;
  const type = async (text: string) => {
    await act(() => {
      area.value = text;
      area.setSelectionRange(text.length, text.length);
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const key = async (init: KeyboardEventInit) => {
    const e = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
    await act(() => {
      area.dispatchEvent(e);
    });
    await act(() => Promise.resolve());
    return e;
  };
  const unmount = () => {
    render(null, root);
    root.remove();
  };
  return { root, area, sent, composer, type, key, unmount };
}

const noSleep = () => Promise.resolve();
function ids() {
  let n = 0;
  return () => "req-" + ++n;
}
function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((a) => (resolve = a));
  return { promise, resolve };
}
// Lets a settle chain with re-posts run to completion inside act.
const flush = () => act(async () => {
  for (let i = 0; i < 50; i++) await Promise.resolve();
});
const accepted = (id: string) => ({ request_id: id, status: "accepted" }) as Receipt;
const pendingReceipt = (id: string) => ({ request_id: id, status: "pending" }) as Receipt;

let cleanup: (() => void)[] = [];
beforeEach(() => localStorage.clear());
afterEach(() => {
  cleanup.forEach((f) => f());
  cleanup = [];
  vi.useRealTimers();
});

test("a pending receipt persists across a reload and a retry reuses the request id", async () => {
  const before = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  receipts.setDraft(before, "c1", "deploy");
  const first = await receipts.send(before, "c1", "follow_up", (id) => Promise.resolve(pendingReceipt(id)));
  expect(first).toMatchObject({ pending: true });

  // A new page load: fresh ids, same storage.
  const after = receipts.create(() => "req-new", noSleep, { storage: localStorage, profileId: "default" });
  expect(receipts.pendingFor(after, "c1")).toEqual({ requestID: "req-1", text: "deploy", mode: "follow_up", attachments: [] });
  expect(receipts.draft(after, "c1")).toBe("deploy");
  const seen: string[] = [];
  const r = await receipts.retry(after, "c1", (id) => (seen.push(id), Promise.resolve(accepted(id))));
  expect(r).toMatchObject({ receipt: { status: "accepted" } });
  expect(seen).toEqual(["req-1"]);
  expect(receipts.pendingFor(after, "c1")).toBe(undefined);
  expect(localStorage.getItem("stead.composer.v1/default/c1")).toBe(null);
});

test("an unknown transport outcome persists and Enter on the same text reuses the id after a reload", async () => {
  const before = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  receipts.setDraft(before, "c1", "hello");
  const r1 = await receipts.send(before, "c1", "steer", () => Promise.reject({ code: "unavailable", message: "socket closed", retryable: true }));
  expect(r1).toMatchObject({ keep: true });
  const after = receipts.create(() => "req-new", noSleep, { storage: localStorage, profileId: "default" });
  const seen: string[] = [];
  await receipts.send(after, "c1", "steer", (id) => (seen.push(id), Promise.resolve(accepted(id))));
  expect(seen).toEqual(["req-1"]);
  expect(receipts.draft(after, "c1")).toBe("");
});

test("drafts are kept per profile and conversation", () => {
  const a = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  const b = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "other" });
  receipts.setDraft(a, "c1", "one");
  receipts.setDraft(a, "c2", "two");
  receipts.setDraft(b, "c1", "three");
  const reloaded = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  expect([receipts.draft(reloaded, "c1"), receipts.draft(reloaded, "c2")]).toEqual(["one", "two"]);
});

test("a newer draft survives an old receipt", async () => {
  const c = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  const d = deferred<Receipt>();
  receipts.setDraft(c, "c1", "first");
  const p = receipts.send(c, "c1", "follow_up", () => d.promise);
  receipts.setDraft(c, "c1", "second thought");
  d.resolve(accepted("req-1"));
  await p;
  expect(receipts.draft(c, "c1")).toBe("second thought");

  // Send again posts the immutable snapshot and leaves the edited draft alone.
  receipts.setDraft(c, "c1", "hello");
  await receipts.send(c, "c1", "follow_up", (id) => Promise.resolve(pendingReceipt(id)));
  receipts.setDraft(c, "c1", "hello, edited");
  const posted: string[] = [];
  await receipts.retry(c, "c1", (id, _conv, text) => (posted.push(`${id}:${text}`), Promise.resolve(accepted(id))));
  expect(posted).toEqual(["req-2:hello"]);
  expect(receipts.draft(c, "c1")).toBe("hello, edited");
});

test("a newer draft in the textarea survives an old receipt", async () => {
  const d = deferred<Receipt>();
  const m = await mount({ answer: () => d.promise });
  cleanup.push(m.unmount);
  await m.type("first");
  await m.key({ key: "Enter" });
  await m.type("typed while sending");
  d.resolve(accepted("req-1"));
  await flush();
  expect(m.area.value).toBe("typed while sending");
  expect(m.root.querySelector(".receipt")?.textContent).toContain("Message accepted");
});

test("check status resolves a pending receipt from the daemon", async () => {
  const c = receipts.create(ids(), noSleep);
  receipts.setDraft(c, "c1", "x");
  await receipts.send(c, "c1", "follow_up", (id) => Promise.resolve(pendingReceipt(id)));
  const looked: string[] = [];
  const r = await receipts.check(c, "c1", (id) => (looked.push(id), Promise.resolve({ request_id: id, status: "settled" } as Receipt)));
  expect(r).toMatchObject({ receipt: { status: "settled" } });
  expect(looked).toEqual(["req-1"]);
  expect(receipts.pendingFor(c, "c1")).toBe(undefined);
  expect(receipts.draft(c, "c1")).toBe("");
});

test("the composer keeps an unknown outcome visible with Check status and Send again", async () => {
  let status: Receipt["status"] = "pending";
  const m = await mount({ answer: (s) => Promise.resolve({ request_id: s.id, status } as Receipt) });
  cleanup.push(m.unmount);
  await m.type("ship it");
  await m.key({ key: "Enter" });
  await flush();
  const buttons = () => Array.from(m.root.querySelectorAll(".receipt button"), (b) => b.getAttribute("aria-label") ?? b.textContent);
  expect(buttons()).toEqual(["Check status", "Send again", "Dismiss — the message may still run"]);
  expect(m.area.value).toBe("ship it");
  status = "accepted";
  await act(async () => {
    (m.root.querySelectorAll(".receipt button")[1] as HTMLButtonElement).click();
  });
  await flush();
  expect(m.sent.map((s) => s.id)).toEqual(Array(7).fill("req-1"));
  expect(m.area.value).toBe("");
  expect(buttons()).toEqual([]);
});

test("a pending receipt from a previous session shows on mount", async () => {
  const before = receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" });
  receipts.setDraft(before, "c1", "left over");
  await receipts.send(before, "c1", "follow_up", (id) => Promise.resolve(pendingReceipt(id)));
  const m = await mount({ composer: receipts.create(ids(), noSleep, { storage: localStorage, profileId: "default" }) });
  cleanup.push(m.unmount);
  expect(m.area.value).toBe("left over");
  expect(m.root.querySelector(".receipt button")?.textContent).toBe("Check status");
});

test("an accepted caption fades after 5 s", async () => {
  vi.useFakeTimers();
  const m = await mount();
  cleanup.push(m.unmount);
  await m.type("hi");
  await m.key({ key: "Enter" });
  await act(() => Promise.resolve());
  expect(m.root.querySelector(".receipt.ok")).not.toBe(null);
  await act(() => {
    vi.advanceTimersByTime(5000);
  });
  expect(m.root.querySelector(".receipt")).toBe(null);
});
