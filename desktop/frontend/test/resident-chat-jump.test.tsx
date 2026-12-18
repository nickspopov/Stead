// Resident Chat quotes: a quote opens its original in Chat (loaded, or read in a
// detached window around it), jumps stack and Back/Escape return one level at a
// time to the reading position before them; Chat stays Chat, Activity's position
// and the seen mark stay; an original that is no Chat item shows a notice.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { ApiEvent, ChatItem, ChatPage, Conversation, Envelope, Info } from "../src/bridge/types";
import { replyRequest } from "../src/composer/reply";
import { cancelChatJump, leaveChatJumps } from "../src/transcript/resident-chat";
import { ArtifactCards } from "../src/media/thumbnail";
import { openNotice } from "../src/notifications/route";
import { info } from "../src/shell/data";
import { attention, attentionState, ingest, observe } from "../src/state/attention";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import type { TranscriptPage, TranscriptSnapshot } from "../src/transcript/completeness";
import { closeReading, reading, readingKey, savedReading } from "../src/transcript/reading";
import { ResidentChat } from "../src/transcript/resident";
import { chatPageRows, chatStore } from "../src/transcript/resident-chat";
import { residentView, setResidentView } from "../src/transcript/resident-mode";
import { media } from "../src/transcript/step";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const id = "c0ffee0000000000000000000000000b";
const conv = (local = { message_id: 0, action_seq: 0 }): Conversation =>
  ({ id, title: "Resident", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false, resident: { mode: "on", epoch: 1, local_reply: local } }) as Conversation;
const txt = (text: string) => ({ text, bytes: text.length, truncated: false });
const at = (m: number) => new Date(Date.UTC(2026, 11, 15, 10, m)).toISOString();
const input = (n: number, extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `m:${n}`, kind: "input", audience: "local", run_id: `r${n}`, message_id: n, text: txt(`question ${n}`), source: { kind: "owner", via: "local" }, outcome: "replied", created_at: at(n), ...extra,
});
const final = (n: number, target: number, extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `f:${n}`, kind: "final", audience: "local", run_id: `r${target}`, message_id: n, target_message_id: target, text: txt(`answer ${n}`), created_at: at(n),
  quote: { key: `m:${target}`, author: "owner", text: `question ${target}` }, ...extra,
});

let all: ChatItem[];
let size: number;
let calls: string[];
let listeners: ((e: Envelope) => void)[];
let gen = 100;
let root: HTMLElement;
const geo = { top: 0 };

const notInChat = JSON.stringify({ code: "not_found", message: "not a Chat item", retryable: false, details: { reason: "not_in_chat" } });
const page = (start: number, end: number): ChatPage => ({
  conversation_id: id, items: all.slice(start, end), has_more: start > 0, ...(start > 0 ? { next_before: `i:${start}` } : {}),
  has_newer: end < all.length, ...(end > start ? { next_after: `i:${end}` } : {}), local_reply: { message_id: 0, action_seq: 0 },
});

beforeEach(() => {
  adopt(++gen);
  localStorage.clear();
  all = [];
  size = 4;
  calls = [];
  listeners = [];
  geo.top = 0;
  attentionState.value = {};
  setResidentView("default", id, "chat");
  info.value = fixture("info") as Info;
  profiles.value = [{ id: "default", name: "Atlas" }];
  window.runtime = { EventsOn: (_: string, f: (e: Envelope) => void) => (listeners.push(f), () => (listeners = listeners.filter((l) => l !== f))) };
  const wrap = (p: string, data: ChatPage) => ({ generation: generation.value, profile_id: p, data: structuredClone(data) });
  const App = {
    Chat: vi.fn(async (p: string, _c: string, before: string) => {
      calls.push(`before:${before}`);
      const end = before ? Number(before.slice(2)) : all.length;
      const { has_newer: _n, next_after: _a, ...rest } = page(Math.max(0, end - size), end);
      return wrap(p, { ...rest, local_reply: { message_id: 2, action_seq: 0 } });
    }),
    ChatAround: vi.fn(async (p: string, _c: string, key: string) => {
      calls.push(`around:${key}`);
      const i = all.findIndex((x) => x.key === key);
      if (i < 0) throw notInChat;
      return wrap(p, page(Math.max(0, i - 1), Math.min(all.length, i + 2)));
    }),
    ChatAfter: vi.fn(async (p: string, _c: string, after: string) => {
      calls.push(`after:${after}`);
      const start = Number(after.slice(2));
      return wrap(p, page(start, Math.min(all.length, start + size)));
    }),
    Context: vi.fn(async () => ({ generation: gen, profile_id: "default", data: fixture("context") })),
  };
  window.go = { main: { App: App as unknown as Record<string, (...a: unknown[]) => Promise<unknown>> } };
  configureTranscriptAPI(() => ({
    snapshot: () => Promise.resolve(fixture("snapshot") as TranscriptSnapshot),
    before: () => Promise.resolve(fixture("history") as TranscriptPage),
    after: () => Promise.resolve({ conversation_id: id, rows: [], has_more: false, runs: [] } as TranscriptPage),
  }));
  root = document.createElement("div");
  document.body.replaceChildren(root);
  // Layout: keyed rows 100 px apart in a 10 px viewport scrolled by geo.top; a revealed row lands at the top.
  Object.defineProperties(root, {
    scrollHeight: { configurable: true, get: () => 100 * root.querySelectorAll(".item[data-key]").length },
    clientHeight: { configurable: true, get: () => 10 },
    clientWidth: { configurable: true, get: () => 700 },
    scrollTop: { configurable: true, get: () => geo.top, set: (v: number) => (geo.top = Math.max(0, v)) },
  });
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    const rows = [...root.querySelectorAll(".item[data-key]")];
    const i = rows.indexOf(this);
    return (i < 0 ? { top: 0, bottom: 10 } : { top: i * 100 - geo.top, bottom: i * 100 + 100 - geo.top }) as DOMRect;
  });
  Element.prototype.scrollIntoView = vi.fn(function (this: Element) {
    geo.top = [...root.querySelectorAll(".item[data-key]")].indexOf(this) * 100;
  });
});

afterEach(() => {
  render(null, root);
  closeReading(readingKey("default", id));
  vi.restoreAllMocks();
  media.Artifacts = undefined;
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

async function mount(c = conv()) {
  await act(() => render(<ResidentChat store={profileStore("default")} conversation={c} />, root));
  await flush();
  return reading(readingKey("default", id)).attach(root, root);
}

const keys = () => [...root.querySelectorAll(".item[data-key]")].map((n) => (n as HTMLElement).dataset.key);
const row = (key: string) => root.querySelector(`.item[data-key="${key}"]`)!;
const quote = (key: string) => act(() => (row(key).querySelector("button.chat-quote") as HTMLElement).click()).then(flush);
const back = () => root.querySelector<HTMLElement>(".chat-back");
const hit = () => root.querySelector<HTMLElement>(".item[data-hit]")?.dataset.key;

/** readAt scrolls to row n with a wheel gesture: READING with row n as the anchor. */
function readAt(n: number) {
  root.dispatchEvent(new WheelEvent("wheel", { deltaY: -120 }));
  geo.top = n * 100;
  root.dispatchEvent(new Event("scroll"));
}

const mode = () => reading(readingKey("default", id)).mode.value;
const send = (kind: string, payload: object) => {
  const event = { seq: 2, cursor: "", profile_id: "default", conversation_id: id, kind, payload } as unknown as ApiEvent;
  ingest(event, null);
  listeners.forEach((l) => l({ generation: gen, profile_id: "default", event } as Envelope));
};

/** hold makes ChatAround wait until the returned release is called. */
function hold(): () => void {
  const app = window.go!.main.App;
  const read = app.ChatAround;
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  app.ChatAround = async (...args) => {
    await held;
    return read(...args);
  };
  return release;
}

test("a notification from Activity leaves the saved Chat anchor for the latest reply", async () => {
  all = [input(1), input(3), input(5), final(6, 1)];
  profileStore("default").conversations.value = [conv()];
  const off = await mount();
  readAt(1);
  await act(() => setResidentView("default", id, "activity"));
  await flush();
  const key = readingKey("default", id);
  expect(savedReading(key)).toMatchObject({ state: "reading", anchorKey: "m:3" });
  await act(async () => openNotice({ generation: gen, profile_id: "default", conversation_id: id }));
  await flush();
  expect(residentView("default", id)).toBe("chat");
  expect(mode()).toBe("following");
  expect(savedReading(key)?.state).toBe("following");
  off();
});

test("a quote of a loaded original scrolls to it in Chat; Back returns to the reading position and Activity's stays", async () => {
  all = [input(1), input(3), input(5), final(6, 1)];
  const off = await mount();
  readAt(1);
  const r = reading(readingKey("default", id));
  const chatKey = readingKey("default", id);
  const activity = savedReading(`${chatKey}#activity`);
  await quote("f:6");
  expect(calls.filter((c) => c.startsWith("around"))).toEqual([]);
  expect(Element.prototype.scrollIntoView).toHaveBeenCalledTimes(1);
  expect(hit()).toBe("m:1");
  expect(back()).not.toBeNull();
  expect(residentView("default", id)).toBe("chat");
  expect(root.querySelector('.seg [aria-checked="true"]')?.textContent).toBe("Chat");
  await act(() => back()!.click());
  await flush();
  expect(back()).toBeNull();
  expect(r.mode.value).toBe("reading");
  expect(geo.top).toBe(100);
  expect(savedReading(chatKey)).toMatchObject({ state: "reading", anchorKey: "m:3" });
  expect(savedReading(`${chatKey}#activity`)).toEqual(activity);
  off();
});

test("a quote of an unloaded original reads a detached window; the main window keeps refreshing; jumps stack and Escape goes back one level", async () => {
  all = [input(1), final(2, 1), input(3), input(4), input(5), input(7), input(9), final(10, 9, { quote: { key: "f:2", author: "agent", text: "answer 2" } }), final(11, 4)];
  size = 4;
  const off = await mount();
  expect(keys()).toEqual(["m:7", "m:9", "f:10", "f:11"]);
  readAt(2);
  const before = geo.top;
  const store = chatStore("default", id);
  const main = store.items.value;
  // f:11 answers m:4, outside the window: the window around it replaces the view, the main window stays in memory.
  await quote("f:11");
  expect(calls).toContain("around:m:4");
  expect(keys()).toEqual(["m:3", "m:4", "m:5"]);
  expect(store.items.value).toBe(main);
  expect(hit()).toBe("m:4");
  expect(root.querySelector(".load-earlier")?.textContent).toBe("Load earlier");
  // A new item arrives: the main window refreshes, the detached window stays on screen.
  all.push(input(12));
  listeners.forEach((l) => l({ generation: gen, profile_id: "default", event: { seq: 2, cursor: "", profile_id: "default", conversation_id: id, kind: "message.appended", payload: { id: 12, role: "user" } } as unknown as ApiEvent } as Envelope));
  await flush();
  expect(store.items.value.at(-1)!.key).toBe("m:12");
  expect(keys()).toEqual(["m:3", "m:4", "m:5"]);
  // Load later meets the main window and merges into it.
  await act(() => ([...root.querySelectorAll("button")].find((b) => b.textContent === "Load later") as HTMLElement).click());
  await flush();
  expect(calls).toContain("after:i:5");
  expect(store.detached.value).toBeNull();
  expect(keys()).toEqual(["m:3", "m:4", "m:5", "m:7", "m:9", "f:10", "f:11", "m:12"]);
  // A second level: the owner input quoting an agent reply, then that reply's own quote.
  await quote("f:10");
  expect(hit()).toBe("f:2");
  expect(keys()).toContain("f:2");
  expect(store.jumps.value).toHaveLength(2);
  await act(() => void document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
  await flush();
  expect(store.jumps.value).toHaveLength(1);
  expect(back()).not.toBeNull();
  await act(() => void document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
  await flush();
  expect(store.jumps.value).toHaveLength(0);
  expect(back()).toBeNull();
  expect(store.detached.value).toBeNull();
  expect(keys().at(-1)).toBe("m:12");
  expect(reading(readingKey("default", id)).mode.value).toBe("reading");
  expect(savedReading(readingKey("default", id))).toMatchObject({ state: "reading", anchorKey: "f:10" });
  expect(before).toBe(200);
  off();
});

test("jumps belong to the conversation: leaving and opening it again keeps the detached window and Back", async () => {
  all = [input(1), input(3), input(5), input(7), input(9), final(10, 1)];
  size = 3;
  let off = await mount();
  await quote("f:10");
  expect(keys()).toEqual(["m:1", "m:3"]);
  off();
  await act(() => render(null, root));
  closeReading(readingKey("default", id));
  off = await mount();
  expect(keys()).toEqual(["m:1", "m:3"]);
  expect(back()).not.toBeNull();
  await act(() => back()!.click());
  await flush();
  expect(keys()).toEqual(["m:7", "m:9", "f:10"]);
  expect(back()).toBeNull();
  off();
});

test("an original that is no Chat item shows a notice and no jump", async () => {
  all = [input(3), final(4, 1, { quote: { key: "m:1", author: "owner", text: "skipped input" } })];
  const off = await mount();
  await quote("f:4");
  expect(calls).toContain("around:m:1");
  expect(row("f:4").querySelector('[role="status"]')?.textContent).toBe("Original is not in Chat");
  expect(back()).toBeNull();
  expect(residentView("default", id)).toBe("chat");
  off();
});

test("an around read never advances the seen mark", async () => {
  // The detached window holds a local reply the main window does not show.
  all = [input(1), final(5, 1), input(6), input(7), input(8), input(10), input(11), final(12, 6, { audience: "slack" })];
  size = 3;
  observe("default", [conv({ message_id: 2, action_seq: 0 })]);
  ingest({ seq: 1, cursor: "", profile_id: "default", conversation_id: id, kind: "resident.reply", payload: { run_id: "r1", kind: "final", audience: "local", message_id: 5 } } as unknown as ApiEvent, null);
  expect(attention("default", id)).toBe("unread");
  const off = await mount();
  await quote("f:12");
  expect(keys()).toContain("f:5");
  expect(chatStore("default", id).detached.value).not.toBeNull();
  expect(attention("default", id)).toBe("unread");
  expect(attentionState.value.default[id].reply!.seen.message_id).toBe(2);
  off();
});

test("an owner input renders the agent message it replies to; a message plays its artifacts; Reply asks the composer to quote", async () => {
  media.Artifacts = ArtifactCards;
  const video = { id: 7, name: "clip.mp4", mime: "video/mp4", bytes: 2048, created_at: at(1) };
  all = [
    { key: "a:3", kind: "message", audience: "slack", run_id: "rx", action_seq: 3, action_id: "resident/rx/c/1", text: txt("Here is the clip.\nSecond line."), created_at: at(1), artifacts: [video] },
    input(4, { quote: { key: "a:3", author: "agent", text: "Here is the clip. Second line." } }),
    input(5, { text: txt(""), quote: { key: "a:3", author: "agent", text: "" } }),
    input(6, { audience: "slack", source: { kind: "channel", via: "slack", relation: "peer" } }),
    input(8),
    final(7, 6, { audience: "slack", quote: { key: "m:6", author: "peer", text: "question 6" } }),
  ];
  size = 10;
  const off = await mount();
  expect(row("a:3").querySelector(".agent-msg .artifact-card video")!.getAttribute("src")).toBe(`/media/${gen}/default/artifacts/7`);
  const q = row("m:4").querySelector(".owner > button.chat-quote")!;
  expect(q.querySelector(".chat-quote-who")!.textContent).toBe("Atlas");
  expect(q.querySelector(".chat-quote-text")!.textContent).toBe("Here is the clip. Second line.");
  expect(row("m:5").querySelector(".chat-quote-text")!.textContent).toBe("Attachment");
  expect(row("m:4").querySelector(".chat-reply")).toBeNull();
  expect(row("f:7").querySelector(".chat-quote-who")!.textContent).toBe("Peer");
  await act(() => (row("a:3").querySelector('.chat-reply[aria-label="Reply"]') as HTMLElement).click());
  expect(replyRequest.value).toEqual({ profileId: "default", conversationId: id, reply: { key: "a:3", text: "Here is the clip. Second line.", audience: "slack" } });
  replyRequest.value = null;
  off();
});

test("Back restores the pixel offset and mode of each level when the originals lie outside the window on screen", async () => {
  all = [input(1), input(2), input(3), input(4), final(5, 1), input(6), input(7), input(8), input(9), input(10), input(11), final(12, 6)];
  const off = await mount();
  expect(keys()).toEqual(["m:9", "m:10", "m:11", "f:12"]);
  readAt(2);
  await quote("f:12");
  expect(keys()).toEqual(["f:5", "m:6", "m:7"]);
  root.dispatchEvent(new WheelEvent("wheel", { deltaY: -120 }));
  geo.top = 150;
  root.dispatchEvent(new Event("scroll"));
  await quote("f:5");
  expect(keys()).toEqual(["m:1", "m:2"]);
  await act(() => back()!.click());
  await flush();
  expect([keys(), geo.top, mode()]).toEqual([["f:5", "m:6", "m:7"], 150, "reading"]);
  await act(() => back()!.click());
  await flush();
  expect([keys(), geo.top, mode()]).toEqual([["m:9", "m:10", "m:11", "f:12"], 200, "reading"]);
  off();
});

test("Back reads the main window again around the saved row when a refresh replaced it", async () => {
  all = [input(1), input(3), input(4), input(5), input(6), input(7), input(8), input(9), final(10, 3)];
  const off = await mount();
  readAt(2);
  await quote("f:10");
  for (let n = 20; n < 40; n++) all.push(input(n));
  send("message.appended", { id: 39, role: "user" });
  await flush();
  const store = chatStore("default", id);
  expect(store.items.value.some((i) => i.key === "m:9")).toBe(false);
  await act(() => back()!.click());
  await flush();
  expect(calls.at(-1)).toBe("around:m:9");
  expect([keys(), geo.top, mode(), store.jumps.value.length]).toEqual([["m:8", "m:9", "f:10"], 100, "reading", 0]);
  off();
});

test("a Back whose re-read of a replaced main window is cancelled or fails keeps its level and the detached window", async () => {
  for (const outcome of ["cancelled", "failed"]) {
    all = [input(1), input(3), input(4), input(5), input(6), input(7), input(8), input(9), final(10, 3)];
    size = 4;
    adopt(++gen);
    attentionState.value = {};
    setResidentView("default", id, "chat");
    observe("default", [conv()]);
    const off = await mount();
    readAt(2);
    await quote("f:10");
    const store = chatStore("default", id);
    const level = store.jumps.value[0];
    for (let n = 20; n < 40; n++) all.push(input(n));
    all.push(final(40, 39));
    send("resident.reply", { run_id: "r39", kind: "final", audience: "local", message_id: 40 });
    await flush();
    expect(store.items.value.some((i) => i.key === "m:9")).toBe(false);
    const app = window.go!.main.App;
    const read = app.ChatAround;
    let release!: () => void;
    app.ChatAround = () => new Promise((ok, fail) => (release = () => (outcome === "failed" ? fail(JSON.stringify({ code: "internal", message: "read failed", retryable: true })) : ok(read("default", id, "m:9", chatPageRows)))));
    await act(() => back()!.click());
    if (outcome === "cancelled") cancelChatJump(store);
    release();
    await flush();
    const pending = (reading(readingKey("default", id)) as unknown as { pending: { anchorKey: string } | null }).pending;
    expect([outcome, keys(), store.jumps.value, back() !== null, pending === null || keys().includes(pending.anchorKey)]).toEqual([outcome, ["m:1", "m:3", "m:4"], [level], true, true]);
    expect(attention("default", id)).toBe("unread");
    app.ChatAround = read;
    await act(() => back()!.click());
    await flush();
    expect([outcome, keys(), geo.top, mode(), store.jumps.value.length]).toEqual([outcome, ["m:8", "m:9", "f:10"], 100, "reading", 0]);
    off();
    await act(() => render(null, root));
    closeReading(readingKey("default", id));
  }
});

test("replies arriving behind a detached window stay unread until the main window shows them", async () => {
  all = [input(1), input(3), input(4), input(5), input(6), input(7), input(8), input(9), final(10, 3)];
  observe("default", [conv()]);
  const off = await mount();
  await quote("f:10");
  all.push(final(12, 9), { key: "a:4", kind: "message", audience: "local", run_id: "r9", action_seq: 4, action_id: "resident/r9/c/1", text: txt("also"), created_at: at(13) });
  send("resident.reply", { run_id: "r9", kind: "final", audience: "local", message_id: 12 });
  send("resident.reply", { run_id: "r9", kind: "message", audience: "local", action_seq: 4 });
  await flush();
  expect(chatStore("default", id).items.value.map((i) => i.key)).toContain("a:4");
  expect(keys()).not.toContain("f:12");
  expect(attention("default", id)).toBe("unread");
  await act(() => back()!.click());
  await flush();
  expect(keys()).toContain("a:4");
  expect(attention("default", id)).toBeNull();
  expect(attentionState.value.default[id].reply!.seen).toEqual({ message_id: 12, action_seq: 4 });
  off();
});

test("a read that a later intent overtook writes nothing", async () => {
  const later: [string, () => unknown][] = [
    ["palette jump", () => (setResidentView("default", id, "activity"), reading(readingKey("default", id)).revealId(9999999))],
    ["loaded quote", () => (row("f:9").querySelector("button.chat-quote") as HTMLElement).click()],
    ["Latest", () => reading(readingKey("default", id)).toLatest()],
    ["send", () => leaveChatJumps(chatStore("default", id))],
  ];
  for (const [name, act_] of later) {
    for (const key of ["f:10", "f:11"]) {
      all = [input(1), input(3), input(4), input(5), input(6), input(7), input(8), final(9, 7), final(10, 3), final(11, 2, { quote: { key: "m:2", author: "owner", text: "gone" } })];
      size = 5;
      adopt(++gen);
      setResidentView("default", id, "chat");
      const off = await mount();
      const release = hold();
      await quote(key);
      const r = reading(readingKey("default", id)) as unknown as { target: string };
      await act(() => void act_());
      const target = r.target;
      release();
      await flush();
      const store = chatStore("default", id);
      expect([name, key, r.target, store.detached.value, store.notInChat.value]).toEqual([name, key, target, null, ""]);
      expect(store.jumps.value.length).toBe(name === "loaded quote" ? 1 : 0);
      off();
      await act(() => render(null, root));
      closeReading(readingKey("default", id));
    }
  }
});

test("tapping a quote again while its original loads keeps the jump", async () => {
  all = [input(1), input(3), input(4), input(5), input(6), input(7), input(8), input(9), final(10, 3)];
  const off = await mount();
  const release = hold();
  const tap = () => (row("f:10").querySelector("button.chat-quote") as HTMLElement).click();
  await act(tap);
  await act(tap);
  release();
  await flush();
  expect(calls.filter((c) => c.startsWith("around"))).toEqual(["around:m:3"]);
  expect([keys(), hit(), chatStore("default", id).jumps.value.length]).toEqual([["m:1", "m:3", "m:4"], "m:3", 1]);
  off();
});
