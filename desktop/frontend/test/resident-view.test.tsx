// The Resident's Chat/Activity view: it survives leaving the conversation, ⇧⌘A
// toggles it, a source link selects Activity, and each view keeps its own position.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info } from "../src/bridge/types";
import { info } from "../src/shell/data";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import type { TranscriptPage, TranscriptSnapshot } from "../src/transcript/completeness";
import { Reading, reading, readingKey, savedReading, sourceJump } from "../src/transcript/reading";
import { ResidentChat } from "../src/transcript/resident";
import { residentView, setResidentView, toggleResidentView } from "../src/transcript/resident-mode";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const id = "c0ffee0000000000000000000000000a";
const conv = { id, title: "Resident", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } } as Conversation;
let root: HTMLElement;

beforeEach(() => {
  adopt(1);
  localStorage.clear();
  setResidentView("default", id, "chat");
  info.value = fixture("info") as Info;
  profiles.value = [{ id: "default", name: "Atlas" }];
  window.runtime = { EventsOn: (_: string, _f: (e: Envelope) => void) => () => {} };
  const App = {
    Chat: vi.fn(async (p: string) => ({ generation: 1, profile_id: p, data: { conversation_id: id, items: [], has_more: false, local_reply: { message_id: 0, action_seq: 0 } } })),
    Context: vi.fn(async () => ({ generation: 1, profile_id: "default", data: fixture("context") })),
  };
  window.go = { main: { App: App as unknown as Record<string, (...a: unknown[]) => Promise<unknown>> } };
  configureTranscriptAPI(() => ({
    snapshot: () => Promise.resolve(fixture("snapshot") as TranscriptSnapshot),
    before: () => Promise.resolve(fixture("history") as TranscriptPage),
    after: () => Promise.resolve({ conversation_id: id, rows: [], has_more: false, runs: [] } as TranscriptPage),
  }));
  root = document.createElement("div");
  document.body.replaceChildren(root);
});

afterEach(() => render(null, root));

async function mount() {
  await act(() => render(<ResidentChat store={profileStore("default")} conversation={conv} />, root));
  for (let i = 0; i < 20; i++) await act(async () => await Promise.resolve());
}

const checked = () => root.querySelector('.seg [aria-checked="true"]')?.textContent;

test("the view survives leaving the Resident; toggleResidentView and a source link switch it", async () => {
  await mount();
  expect(checked()).toBe("Chat");
  await act(() => (root.querySelectorAll<HTMLElement>(".seg button")[1]).click());
  expect(checked()).toBe("Activity");
  await act(() => render(null, root));
  await mount();
  expect(checked()).toBe("Activity");
  await act(() => toggleResidentView("default", id));
  expect(checked()).toBe("Chat");
  expect(root.querySelector(".chat-mode [aria-label='Refresh chat and delivery states']")).not.toBeNull();
  // A source link targets raw rows: Activity, and it stays selected once the jump is done.
  await act(() => {
    sourceJump.value = reading(readingKey("default", id));
  });
  await act(() => {
    sourceJump.value = null;
  });
  expect(checked()).toBe("Activity");
  expect(residentView("default", id)).toBe("activity");
});

test("a source jump to a message Chat shows too reveals it in Activity and leaves Chat's position", async () => {
  const input = { key: "m:101", kind: "input", audience: "local", run_id: "r", message_id: 101, text: { text: "Count the files in ~/projects", bytes: 29 } };
  window.go!.main.App.Chat = async (p: unknown) => ({ generation: 1, profile_id: p, data: { conversation_id: id, items: [input], has_more: false, local_reply: { message_id: 0, action_seq: 0 } } });
  const scrolled = vi.fn();
  Element.prototype.scrollIntoView = scrolled;
  await mount();
  const r = reading(readingKey("default", id));
  const off = r.attach(root, root);
  expect(root.querySelector('[data-kind="input"]')).not.toBeNull();
  await act(() => {
    sourceJump.value = r;
    r.revealId(101);
  });
  for (let i = 0; i < 20; i++) await act(async () => await Promise.resolve());
  expect(checked()).toBe("Activity");
  const shown = scrolled.mock.instances as unknown as HTMLElement[];
  expect(shown.map((el) => [el.dataset.id, el.isConnected])).toEqual([["101", true]]);
  await act(() => {
    sourceJump.value = null;
  });
  await act(() => toggleResidentView("default", id));
  expect(checked()).toBe("Chat");
  expect(r.mode.value).toBe("following");
  expect(savedReading(readingKey("default", id))).toMatchObject({ state: "following" });
  off();
});

/** A scroller of 30 rows of 100 px with a 400 px viewport (jsdom has no layout). */
function scroller() {
  const geo = { top: 0 };
  const el = document.createElement("div");
  for (let i = 0; i < 30; i++) {
    const row = document.createElement("div");
    row.dataset.key = `m:${i}`;
    row.dataset.id = String(i);
    row.getBoundingClientRect = () => ({ top: i * 100 - geo.top, bottom: i * 100 + 100 - geo.top }) as DOMRect;
    el.appendChild(row);
  }
  Object.defineProperties(el, {
    scrollHeight: { get: () => 3000 },
    clientHeight: { get: () => 400 },
    clientWidth: { get: () => 700 },
    scrollTop: { get: () => geo.top, set: (v: number) => (geo.top = Math.max(0, Math.min(v, 2600))) },
  });
  el.getBoundingClientRect = () => ({ top: 0, bottom: 400 }) as DOMRect;
  document.body.appendChild(el);
  return el;
}

/** readAt scrolls the reader to row n with a wheel gesture. */
function readAt(el: HTMLElement, n: number) {
  el.dispatchEvent(new WheelEvent("wheel", { deltaY: -120 }));
  el.scrollTop = n * 100;
  el.dispatchEvent(new Event("scroll"));
}

test("Chat and Activity keep separate positions; a waiting jump is no view's position", () => {
  const el = scroller();
  const r = new Reading("h/p/c");
  const off = r.attach(el, el);
  readAt(el, 5);
  r.persistAs("h/p/c#activity");
  expect(r.mode.value).toBe("following");
  r.sync();
  expect(el.scrollTop).toBe(2600);
  readAt(el, 12);
  r.persistAs("h/p/c");
  r.sync();
  expect(r.mode.value).toBe("reading");
  expect(el.scrollTop).toBe(500);
  expect(savedReading("h/p/c#activity")).toMatchObject({ state: "reading", anchorKey: "m:12" });
  // A source jump into Activity keeps its target and leaves Chat's saved position alone.
  r.revealId(99);
  r.persistAs("h/p/c#activity");
  expect(r.mode.value).toBe("reading");
  expect(savedReading("h/p/c")).toMatchObject({ anchorKey: "m:5" });
  off();
});
