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
  const r = await receipts.retry(after, "c1", receipts.pendingFor(after, "c1")!.requestID, (id) => (seen.push(id), Promise.resolve(accepted(id))));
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
  await receipts.retry(c, "c1", receipts.pendingFor(c, "c1")!.requestID, (id, _conv, text) => (posted.push(`${id}:${text}`), Promise.resolve(accepted(id))));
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
});

test("check status resolves a pending receipt from the daemon", async () => {
  const c = receipts.create(ids(), noSleep);
  receipts.setDraft(c, "c1", "x");
  await receipts.send(c, "c1", "follow_up", (id) => Promise.resolve(pendingReceipt(id)));
  const looked: string[] = [];
  const r = await receipts.check(c, "c1", receipts.pendingFor(c, "c1")!, (id) => (looked.push(id), Promise.resolve({ request_id: id, status: "settled" } as Receipt)));
  expect(r).toMatchObject({ receipt: { status: "settled" } });
  expect(looked).toEqual(["req-1"]);
  expect(receipts.pendingFor(c, "c1")).toBe(undefined);
  expect(receipts.draft(c, "c1")).toBe("");
});

test("a pending request id that cannot be saved is never posted and the draft stays", async () => {
  const store = new Map<string, string>();
  let full = false;
  const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => { if (full) throw new DOMException("full", "QuotaExceededError"); store.set(k, v); }, removeItem: (k: string) => void store.delete(k) };
  const c = receipts.create(ids(), noSleep, { storage, profileId: "default" });
  receipts.setDraft(c, "c1", "hello");
  full = true;
  const seen: string[] = [];
  const submit = (id: string) => (seen.push(id), Promise.resolve(accepted(id)));
  expect(receipts.send(c, "c1", "follow_up", submit)).toBe("unsaved");
  expect(receipts.send(c, "c1", "follow_up", submit)).toBe("unsaved");
  expect(seen).toEqual([]);
  expect(receipts.pendingFor(c, "c1")).toBe(undefined);
  expect(receipts.draft(c, "c1")).toBe("hello");
  expect(store.get("stead.composer.v1/default/c1")).toBe(JSON.stringify({ draft: "hello" }));
});

test("a refused new send keeps the earlier unknown-outcome request", async () => {
  const store = new Map<string, string>();
  let full = false;
  const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => { if (full) throw new DOMException("full", "QuotaExceededError"); store.set(k, v); }, removeItem: (k: string) => void store.delete(k) };
  const c = receipts.create(ids(), noSleep, { storage, profileId: "default" });
  receipts.setDraft(c, "c1", "first");
  await receipts.send(c, "c1", "follow_up", () => Promise.reject({ code: "unavailable", message: "socket closed", retryable: true }));
  full = true;
  expect(receipts.send(c, "c1", "follow_up", () => Promise.resolve(accepted("x")), "second")).toBe("unsaved");
  expect(receipts.pendingFor(c, "c1")).toMatchObject({ requestID: "req-1", text: "first" });
});

// Two composers on one storage: two tabs, or the page before and after a reload.
const key = "stead.composer.v1/default/c1";
const tab = (name: string) => {
  let n = 0;
  return receipts.create(() => `${name}-${++n}`, noSleep, { storage: localStorage, profileId: "default" });
};
const lost = () => Promise.reject({ code: "unavailable", message: "offline", retryable: true });
const refuse = () => Promise.reject({ code: "invalid_request", message: "no", retryable: false });
const list = (c: receipts.Composer) => receipts.messages(c, "c1").map((m) => `${m.requestID}:${m.text}:${m.state ?? "unknown"}`);
const post = (c: receipts.Composer, text: string, submit: receipts.SubmitFn) => receipts.send(c, "c1", "follow_up", submit, text) as Promise<receipts.SendResult>;

test("each record keeps its whole snapshot and its outcome; the storage refusing Retry keeps the refused one", async () => {
  const store = new Map<string, string>();
  let full = false;
  const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => { if (full) throw new DOMException("full", "QuotaExceededError"); store.set(k, v); }, removeItem: (k: string) => void store.delete(k) };
  let n = 0;
  const c = receipts.create(() => `req-${++n}`, noSleep, { storage, profileId: "default", attachments: () => ["f1"] });
  const quote = { key: "a:7", text: "Which?", audience: "local" as const };
  receipts.setReply(c, "c1", quote);
  await receipts.send(c, "c1", "follow_up", refuse, "ship it", false, 3, true, { replaces: "g1" });
  const [failed] = receipts.messages(c, "c1");
  expect(failed).toEqual({ requestID: "req-1", text: "ship it", mode: "follow_up", attachments: ["f1"], epoch: 3, replyTo: quote, goal: { replaces: "g1" }, state: "failed", error: "no" });
  full = true;
  const seen: string[] = [];
  expect(receipts.resend(c, "c1", failed, 4, (id) => (seen.push(id), lost()))).toBe("unsaved");
  expect(receipts.messages(c, "c1")).toEqual([failed]);
  full = false;
  await receipts.resend(c, "c1", failed, 4, (id) => (seen.push(id), lost()));
  expect(seen).toEqual(["req-3"]);
  expect(receipts.messages(c, "c1")).toEqual([{ requestID: "req-3", text: "ship it", mode: "follow_up", attachments: ["f1"], epoch: 4, replyTo: quote, goal: { replaces: "g1" } }]);
});

test("a page of an earlier release finds the newest message not accepted, and what it writes is read back", async () => {
  const c = tab("n");
  await post(c, "A", lost);
  await post(c, "B", refuse);
  await post(c, "C", (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w3" } as Receipt));
  expect(list(c)).toEqual(["n-1:A:unknown", "n-2:B:failed", "n-3:C:accepted"]);
  expect(JSON.parse(localStorage.getItem(key)!).pending).toMatchObject({ requestID: "n-2", text: "B" });
  // It writes these three fields only.
  localStorage.setItem(key, JSON.stringify({ draft: "typed there", pending: { requestID: "old-1", text: "D", mode: "steer", attachments: [] } }));
  const back = tab("m");
  expect(receipts.draft(back, "c1")).toBe("typed there");
  expect(list(back)).toEqual(["old-1:D:unknown"]);
  await post(back, "E", lost);
  expect(list(back)).toEqual(["old-1:D:unknown", "m-1:E:unknown"]);
});

test("two tabs never overwrite each other's messages, and one that was dealt with in one is not sent from the other", async () => {
  const a = tab("a");
  const b = tab("b");
  receipts.setDraft(b, "c1", "");
  await post(a, "A", lost);
  await post(b, "B", refuse);
  receipts.setDraft(a, "c1", "typing");
  receipts.setDraft(b, "c1", "typing too");
  expect(list(a)).toEqual(["a-1:A:unknown", "b-1:B:failed"]);
  const failed = receipts.messages(b, "c1")[1];
  const seen: string[] = [];
  const submit: receipts.SubmitFn = (id) => (seen.push(id), lost());
  // b's refused message, retried in a: neither Retry nor Send again in b posts it once more.
  await receipts.resend(a, "c1", failed, 0, submit);
  expect(receipts.resend(b, "c1", failed, 0, submit)).toBe("gone");
  expect(receipts.retry(b, "c1", failed.requestID, submit)).toBe("gone");
  receipts.dismiss(a, "c1", "a-1");
  expect(receipts.retry(b, "c1", "a-1", submit)).toBe("gone");
  expect(seen).toEqual(["a-2"]);
  expect(list(b)).toEqual(["a-2:B:unknown"]);
});

test("a tab that settles a message leaves the draft that another tab is writing", async () => {
  const a = tab("a");
  const b = tab("b");
  await post(a, "A", lost);
  expect(receipts.draft(b, "c1")).toBe("");
  receipts.setDraft(a, "c1", "the next thought");
  receipts.dismiss(b, "c1", "a-1");
  expect(receipts.draft(tab("n"), "c1")).toBe("the next thought");
  await post(b, "B", refuse);
  await receipts.check(b, "c1", receipts.messages(b, "c1")[0], (id) => Promise.resolve({ request_id: id, status: "accepted", work_id: "w", work_status: "completed" } as Receipt));
  expect(JSON.parse(localStorage.getItem(key)!)).toEqual({ draft: "the next thought" });
});
