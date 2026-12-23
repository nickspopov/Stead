// Port of the former composer.test.js (node:test) to vitest.
import { expect, test } from "vitest";
import * as C from "../src/composer/receipts";

// The ported cases use loosely shaped receipts and errors, as the original did.
const create = C.create as (...a: any[]) => any;
const setDraft = C.setDraft as (...a: any[]) => void;
const draft = C.draft as (...a: any[]) => string;
const busy = C.busy as (...a: any[]) => boolean;
const send = C.send as (...a: any[]) => any;
const settle = C.settle as (...a: any[]) => Promise<any>;

function ids() {
  let n = 0;
  return () => "req-" + ++n;
}
function deferred() {
  let resolve!: (v: unknown) => void, reject!: (e: unknown) => void;
  const promise = new Promise((a, b) => { resolve = a; reject = b; });
  return { promise, resolve, reject };
}

test("double click while in flight sends once", async () => {
  const c = create(ids());
  const calls: any[] = [];
  const d = deferred();
  const submit = (id: string, _conv: string, text: string, mode: string) => { calls.push({ id, text, mode }); return d.promise; };
  setDraft(c, "a", "hello");
  const first = send(c, "a", "follow_up", submit);
  expect(busy(c, "a")).toBe(true);
  expect(send(c, "a", "follow_up", submit)).toBe(null);
  d.resolve({ request_id: "req-1" });
  await first;
  expect(calls.map((x: any) => x.id)).toEqual(["req-1"]);
  expect(draft(c, "a")).toBe("");
  expect(busy(c, "a")).toBe(false);
});

test("retry after unknown outcome reuses the request id", async () => {
  const c = create(ids());
  const seen: any[] = [];
  let fail = true;
  const submit = (id: string) => { seen.push(id); return fail ? Promise.reject({ code: "unavailable", retryable: true }) : Promise.resolve({}); };
  setDraft(c, "a", "hello");
  const r1 = await send(c, "a", "follow_up", submit);
  expect(r1.keep).toBe(true);
  expect(draft(c, "a")).toBe(""); // the message has the text now
  fail = false;
  setDraft(c, "a", "hello");
  await send(c, "a", "follow_up", submit);
  expect(seen).toEqual(["req-1", "req-1"]);
});

test("text typed during flight survives the acknowledgement", async () => {
  const c = create(ids());
  const d = deferred();
  setDraft(c, "a", "first");
  const p = send(c, "a", "follow_up", () => d.promise);
  setDraft(c, "a", "first and more");
  d.resolve({});
  await p;
  expect(draft(c, "a")).toBe("first and more");
});

test("changed text or a definitive rejection gets a new request id", async () => {
  const c = create(ids());
  const seen: any[] = [];
  const submit = (id: string) => { seen.push(id); return Promise.reject({ code: "too_large", retryable: false }); };
  setDraft(c, "a", "x");
  const r = await send(c, "a", "follow_up", submit);
  expect(r.keep).toBe(false);
  setDraft(c, "a", "x");
  await send(c, "a", "follow_up", submit);
  setDraft(c, "a", "y");
  await send(c, "a", "follow_up", submit);
  expect(seen).toEqual(["req-1", "req-2", "req-3"]);
});

test("conversations do not share pending state", async () => {
  const c = create(ids());
  const d = deferred();
  setDraft(c, "a", "one");
  setDraft(c, "b", "two");
  const pa = send(c, "a", "follow_up", () => d.promise);
  const pb = send(c, "b", "follow_up", () => Promise.resolve({}));
  expect(pb).not.toBe(null);
  await pb;
  expect(busy(c, "a")).toBe(true);
  d.resolve({});
  await pa;
});

test("empty draft sends nothing", () => {
  const c = create(ids());
  setDraft(c, "a", "   ");
  expect(send(c, "a", "follow_up", () => expect.unreachable("submitted"))).toBe(null);
});

const noSleep = () => Promise.resolve();

test("a pending receipt is re-posted with the same id until accepted", async () => {
  const c = create(ids(), noSleep);
  const seen: any[] = [];
  const answers = ["pending", "pending", "accepted"];
  const submit = (id: string) => { seen.push(id); return Promise.resolve({ status: answers.shift() }); };
  setDraft(c, "a", "hello");
  const sent = send(c, "a", "follow_up", submit);
  expect(send(c, "a", "follow_up", submit)).toBe(null); // still in flight while re-posting
  const r = await sent;
  expect(r.receipt.status).toBe("accepted");
  expect(seen).toEqual(["req-1", "req-1", "req-1"]);
  expect(draft(c, "a")).toBe("");
});

test("re-posting stops on a rejection and frees the id", async () => {
  const c = create(ids(), noSleep);
  const seen: any[] = [];
  let n = 0;
  const submit = (id: string) => {
    seen.push(id);
    return n++ === 0 ? Promise.resolve({ status: "pending" }) : Promise.reject({ code: "invalid_request", retryable: true, details: { receipt_status: "rejected" } });
  };
  setDraft(c, "a", "hello");
  const r = await send(c, "a", "follow_up", submit);
  expect(r.keep).toBe(false);
  expect(C.messages(c, "a")).toMatchObject([{ text: "hello", state: "failed" }]);
  expect(seen).toEqual(["req-1", "req-1"]);
});

test("a receipt still pending after the attempts keeps the message and the id", async () => {
  const c = create(ids(), noSleep);
  const seen: any[] = [];
  let status = "pending";
  const submit = (id: string) => { seen.push(id); return Promise.resolve({ status }); };
  setDraft(c, "a", "hello");
  const r = await send(c, "a", "follow_up", submit);
  expect(r.pending).toBe(true);
  expect(seen.length).toBe(6); // first POST + 5 re-POSTs
  expect(seen.every((id: string) => id === "req-1")).toBe(true);
  status = "accepted";
  setDraft(c, "a", "hello");
  await send(c, "a", "follow_up", submit);
  expect(seen[seen.length - 1]).toBe("req-1");
  expect(draft(c, "a")).toBe("");
});

test("settle waits longer between re-posts", async () => {
  const waits: any[] = [];
  const answers = ["pending", "pending", "settled"];
  const r = await settle(() => Promise.resolve({ status: answers.shift() }), (ms: number) => { waits.push(ms); return Promise.resolve(); });
  expect(r.status).toBe("settled");
  expect(waits).toEqual([500, 1000]);
});

test("a rejected receipt frees the request id even when retryable", async () => {
  const c = create(ids());
  const seen: any[] = [];
  const submit = (id: string) => { seen.push(id); return Promise.reject({ code: "invalid_request", retryable: true, details: { receipt_status: "rejected" } }); };
  setDraft(c, "a", "hello");
  const r = await send(c, "a", "follow_up", submit);
  expect(r.keep).toBe(false);
  setDraft(c, "a", "hello");
  await send(c, "a", "follow_up", submit);
  expect(seen).toEqual(["req-1", "req-2"]);
});
