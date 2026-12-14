// Imported history (origin "archive"): a ⌘K message hit opens the read-only
// archive, before its sidebar page is loaded, and reveals the exact row even
// when it is far older than the loaded pages, with bounded history reads.
// Imported rows render with their own dates, labelled as imported.
import { afterEach, beforeEach, expect, test, vi, type Mock } from "vitest";
import type { Conversation, Envelope } from "../src/bridge/types";

const archiveID = "archive-0123456789abcdef0123456789abcdef";
const first = 1000;
const last = 1999;
const start = Date.UTC(2025, 8, 20, 9, 0);
const header: Conversation = { id: archiveID, title: "Export settings", origin: "archive", writable: false, model: { provider: "", model: "" }, active: false, last_activity_at: new Date(start + (last - first) * 60_000).toISOString() };

function row(id: number) {
  const user = id % 2 === 0;
  const text = id === 1010 ? "needle deep in the archive" : id === 1012 ? '[board action: Approve] (conversation board "Plan", revision 1)\n{}' : `message ${id}`;
  return { id, kind: user ? "user" : "assistant", created_at: new Date(start + (id - first) * 60_000).toISOString(), text: { text, bytes: text.length }, source: { kind: "import", via: "local-code", id: "src", name: "Export settings" } };
}

/** page answers ids in (after, before) of the synthetic archive, newest `limit` for before= and oldest for after=. */
function page(before: number, after: number, limit: number, newest: boolean) {
  const ids: number[] = [];
  for (let id = Math.max(first, after + 1); id < Math.min(last + 1, before); id++) ids.push(id);
  const has_more = ids.length > limit;
  const got = newest ? ids.slice(-limit) : ids.slice(0, limit);
  return { conversation_id: archiveID, rows: got.map(row), has_more, runs: [], oldest_id: got[0], newest_id: got.at(-1) };
}

type Bound = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, Mock<Bound>>;
let dispose: (() => void) | null = null;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  Element.prototype.scrollIntoView = vi.fn();
  window.runtime = { EventsOn: (_name: string, _fn: (e: Envelope) => void) => () => {} };
  app = {
    Profiles: vi.fn<Bound>(() => reply({ profiles: [{ id: "default", name: "Stead" }] }, "")),
    Info: vi.fn<Bound>(() => reply({ product: "Stead", protocol_version: 2, capabilities: ["search", "model.set", "context", "conversations.archive"], default_model: { provider: "p", model: "m" } }, "")),
    Conversations: vi.fn<Bound>((_p, origin) => reply({ conversations: origin === "archive" ? [] : [{ ...header, id: "c1", title: "live", origin: "local", writable: true }] })),
    Snapshot: vi.fn<Bound>((_p, id, limit) => reply({ conversation: id === archiveID ? header : { ...header, id }, queue: { items: [] }, ...page(last + 1, 0, limit as number, true) })),
    History: vi.fn<Bound>((_p, _id, before, limit) => reply(page(before as number, 0, limit as number, true))),
    HistoryAfter: vi.fn<Bound>((_p, _id, after, limit) => reply(page(last + 1, after as number, limit as number, false))),
    Context: vi.fn<Bound>(() => Promise.reject({ code: "not_found", message: "no context" })),
    Search: vi.fn<Bound>((_p, q) => reply({ query: q, hits: [{ conversation_id: archiveID, message_id: 1010, role: "user", snippet: { text: "needle deep in the archive", bytes: 26 } }] })),
  };
  window.go = { main: { App: { Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }), ...app } } };
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

async function until<T>(fn: () => T | null | undefined | false, ms = 2000): Promise<T> {
  const end = performance.now() + ms;
  for (;;) {
    const v = fn();
    if (v) return v;
    if (performance.now() > end) throw new Error("timed out");
    await new Promise((r) => setTimeout(r, 0));
  }
}

async function mount() {
  const { boot } = await import("../src/main");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = boot(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

function press(code: string, init: KeyboardEventInit = {}) {
  const e = new KeyboardEvent("keydown", { code, key: init.key ?? code, bubbles: true, cancelable: true, ...init });
  (document.activeElement && document.activeElement !== document.body ? document.activeElement : window).dispatchEvent(e);
}

function type(text: string) {
  const el = document.activeElement as HTMLInputElement;
  el.value = text;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const revealed = (id: number) => (Element.prototype.scrollIntoView as Mock).mock.instances.some((el) => (el as unknown as HTMLElement).dataset.id === String(id));

async function jumpToHit() {
  press("KeyK", { metaKey: true });
  await until(() => document.querySelector(".palette-input"));
  type("needle");
  const hit = await until(() => [...document.querySelectorAll<HTMLElement>(".palette-row")].find((r) => r.textContent?.includes("needle deep")));
  expect(hit.textContent).toContain("Imported history");
  hit.click();
}

test("a ⌘K hit opens an unlisted archive and reveals a row 19 pages back with two history reads", async () => {
  const root = await mount();
  await jumpToHit();
  const target = await until(() => root.querySelector<HTMLElement>('.transcript-scroll .item[data-id="1010"]'));
  await until(() => revealed(1010));
  expect(target.textContent).toContain("needle deep");
  expect(app.History).toHaveBeenCalledTimes(1);
  expect(app.History).toHaveBeenCalledWith("default", archiveID, 1011, 50);
  // The first load's catch-up from the newest row, and the jump's page after the target.
  expect(app.HistoryAfter.mock.calls.map((c) => c[2])).toEqual([last, 1010]);
  expect(app.Snapshot.mock.calls.filter((c) => c[1] === archiveID && c[2] !== 1)).toHaveLength(1);
  expect(app.Context).not.toHaveBeenCalled();
  // The unknown range between the window (1000-1060) and the snapshot (1950-1999) is one gap row.
  expect(root.querySelectorAll(".gap-row")).toHaveLength(1);
  const { reading, readingKey } = await import("../src/transcript/reading");
  expect(reading(readingKey("default", archiveID)).mode.value).toBe("reading");

  // A second hit inside that gap reads its own window and splits the gap in two.
  const { openMessage } = await import("../src/palette/palette");
  openMessage(archiveID, 1500);
  await until(() => revealed(1500));
  expect(app.History.mock.calls.map((c) => c[2])).toEqual([1011, 1501]);
  expect(root.querySelectorAll(".gap-row")).toHaveLength(2);
});

test("imported rows show their dates labelled as imported; assistant rows stay assistant; no board action", async () => {
  const root = await mount();
  await jumpToHit();
  const user = await until(() => root.querySelector<HTMLElement>('.item[data-id="1010"]'));
  expect(user.querySelector(".owner .cap")!.textContent).toMatch(/^Imported · Sep 20, 2025 · \d\d:\d\d$/);
  expect(user.textContent).not.toContain("Earlier message");
  expect(user.querySelector("time")!.getAttribute("datetime")).toBe(row(1010).created_at);
  expect(root.querySelector('.item[data-id="1011"] .agent-msg')).not.toBeNull();
  const board = root.querySelector<HTMLElement>('.item[data-id="1012"]')!;
  expect(board.querySelector(".board-action")).toBeNull();
  expect(board.textContent).toContain("[board action: Approve]");
  expect(root.querySelector(".composer textarea, .composer-slot textarea")).toBeNull();
});

test("live-chat commands are not listed while an archive is on screen", async () => {
  await mount();
  await jumpToHit();
  await until(() => revealed(1010));
  press("KeyK", { metaKey: true });
  await until(() => document.querySelector(".palette-input"));
  type("model");
  await new Promise((r) => setTimeout(r, 0));
  expect([...document.querySelectorAll(".palette-row")].some((r) => r.textContent?.includes("Switch model"))).toBe(false);
});

test("a later jump wins over an earlier one still loading", async () => {
  await mount();
  const { openMessage } = await import("../src/palette/palette");
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  app.History.mockImplementationOnce(async (_p, _id, before, limit) => (await held, reply(page(before as number, 0, limit as number, true))));
  openMessage(archiveID, 1010);
  await until(() => app.History.mock.calls.length === 1);
  openMessage(archiveID, 1500);
  release();
  await until(() => revealed(1500));
  await new Promise((r) => setTimeout(r, 20));
  expect(revealed(1010)).toBe(false);
  expect(app.History.mock.calls.length).toBeLessThanOrEqual(2);
});

test("a superseded archive lookup leaves no jump waiting on a later sidebar open", async () => {
  await mount();
  const { openMessage } = await import("../src/palette/palette");
  const { reading, readingKey } = await import("../src/transcript/reading");
  let release!: () => void;
  const held = new Promise<void>((resolve) => (release = resolve));
  app.Snapshot.mockImplementationOnce(async () => (await held, reply({ conversation: header })));
  openMessage(archiveID, 1010);
  openMessage("c1", 1990);
  release();
  await until(() => revealed(1990));
  expect(reading(readingKey("default", archiveID)).mode.value).toBe("following");
});
