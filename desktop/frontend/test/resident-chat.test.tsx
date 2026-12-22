// Resident chat view: only communication, honest audience and delivery labels,
// refresh by events and reconnect, paging across missed bursts, stale replies,
// and the seen watermark moving only for rendered local replies.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { ApiEvent, ChatItem, ChatPage, Conversation, Envelope, Info, ReplyMark } from "../src/bridge/types";
import { info } from "../src/shell/data";
import { attentive } from "../src/shell/state";
import { attention } from "../src/state/attention";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import type { TranscriptPage, TranscriptSnapshot } from "../src/transcript/completeness";
import { reading, readingKey, sourceJump } from "../src/transcript/reading";
import { ResidentChat } from "../src/transcript/resident";
import { catchUpPages, chatStore, refreshChat } from "../src/transcript/resident-chat";
import { setResidentView } from "../src/transcript/resident-mode";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const id = "c0ffee00000000000000000000000009";
const conv = (local = { message_id: 0, action_seq: 0 }): Conversation =>
  ({ id, title: "Resident", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false, resident: { mode: "on", epoch: 1, local_reply: local } }) as Conversation;
const txt = (text: string, truncated = false) => ({ text, bytes: text.length, truncated });
const at = (m: number) => new Date(Date.UTC(2026, 11, 15, 10, m)).toISOString();

const input = (n: number, text: string, outcome: string, via = "local", extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `m:${n}`, kind: "input", audience: via === "slack" ? "slack" : "local", run_id: `r${n}`, message_id: n, text: txt(text), source: { kind: "owner", via }, outcome, created_at: at(n), ...extra,
});
const final = (n: number, target: number, text: string, audience: "local" | "slack" = "local"): ChatItem => ({
  key: `f:${n}`, kind: "final", audience, run_id: `r${target}`, message_id: n, target_message_id: target, text: txt(text), created_at: at(n),
});
const action = (seq: number, kind: "message" | "reaction", text: string, audience: "local" | "slack", extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `a:${seq}`, kind, audience, run_id: "rx", action_seq: seq, action_id: `resident/rx/call/${seq}`, text: txt(text), created_at: at(50 + seq), ...extra,
});

/** server pages `all` (oldest first) newest-first by index cursors, `size` per page. */
let all: ChatItem[];
let size: number;
let chatCalls: string[];
let gen = 10;
let listeners: ((e: Envelope) => void)[];
let gate: Promise<void> | null;
let root: HTMLElement;
/** Watermarks the server reads with successive pages; the last one repeats. */
let marks: ReplyMark[];

function serve(before: string): ChatPage {
  const end = before ? Number(before.slice(2)) : all.length;
  const start = Math.max(0, end - size);
  const mark = marks.length > 1 ? marks.shift()! : (marks[0] ?? { message_id: 0, action_seq: 0 });
  return { conversation_id: id, items: all.slice(start, end), has_more: start > 0, ...(start > 0 ? { next_before: `i:${start}` } : {}), local_reply: mark };
}

beforeEach(() => {
  gen++;
  adopt(gen);
  all = [];
  marks = [];
  size = 50;
  chatCalls = [];
  listeners = [];
  gate = null;
  attentive.value = true;
  setResidentView("default", id, "chat");
  info.value = fixture("info") as Info;
  profiles.value = [{ id: "default", name: "Stead" }];
  window.runtime = { EventsOn: (_: string, f: (e: Envelope) => void) => (listeners.push(f), () => (listeners = listeners.filter((l) => l !== f))) };
  const App = {
    Chat: vi.fn(async (p: string, _c: string, before: string) => {
      chatCalls.push(before);
      const g = generation.value;
      const data = serve(before);
      if (gate) await gate;
      return { generation: g, profile_id: p, data: structuredClone(data) };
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
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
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
}

async function emit(e: Partial<Envelope> & { event?: unknown }) {
  listeners.forEach((l) => l({ generation: gen, ...e } as Envelope));
  await flush();
}
/** list publishes the row as the shell does after an event: what the host says is unseen. */
const list = (reply?: ReplyMark) => (profileStore("default").conversations.value = [{ ...conv(reply), attention: reply ? { reply } : {} }]);
async function event(kind: string, payload: Record<string, unknown> = {}) {
  const e = { seq: 1, cursor: "", profile_id: "default", conversation_id: id, kind, payload } as unknown as ApiEvent;
  await emit({ profile_id: "default", event: e });
}

const keys = () => [...root.querySelectorAll(".item[data-key]")].map((n) => (n as HTMLElement).dataset.key);
const row = (key: string) => root.querySelector(`.item[data-key="${key}"]`)!;
const text = (el: Element | null) => (el?.textContent ?? "").replace(/\s+/g, " ").trim();

test("one running marker follows the latest input of each run, even across a reply", async () => {
  all = [input(1, "Start", "running"), action(1, "message", "Checking.", "local"),
    input(2, "Also this", "running", "local", { run_id: "r1" }), input(3, "Separate", "running")];
  await mount();
  expect(row("m:1").querySelector(".chat-outcome")).toBeNull();
  expect(text(row("m:2").querySelector(".chat-outcome"))).toContain("Working");
  expect(text(row("m:3").querySelector(".chat-outcome"))).toContain("Working");
});

test("Chat shows only communication with honest audience and delivery labels; Activity shows the raw transcript", async () => {
  all = [
    input(1, "Hi", "replied"),
    final(2, 1, "Hello."),
    input(3, "Thanks, no answer needed", "silent", "slack"),
    input(4, "Draft it", "unsent"),
    input(5, "Come back with the result", "replied", "slack"),
    action(1, "message", "Working on it.", "slack", { target_message_id: 5, quote: { key: "m:5", author: "owner", text: "Come back with the result" } }),
    action(2, "message", "Done: report attached.", "slack", { target_message_id: 3, delivery: "queued", quote: { key: "m:3", author: "owner", text: "Thanks, no answer needed" } }),
    action(3, "reaction", "eyes", "slack", { target_message_id: 5, delivery: "delivered" }),
    input(9, "Long one", "running", "local", { text: txt("Long", true) }),
  ];
  await mount();
  expect(keys()).toEqual(["m:1", "f:2", "m:3", "m:4", "m:5", "a:1", "a:2", "m:9"]);
  expect(text(row("m:1").querySelector(".owner .bubble"))).toBe("Hi");
  expect(text(row("f:2").querySelector(".msg-head"))).toMatch(/^Stead\d\d:\d\d$/);
  expect(text(row("m:3").querySelector(".cap"))).toMatch(/^via Slack · \d\d:\d\d · No reply$/);
  expect(text(row("m:4").querySelector(".cap"))).toMatch(/· Reply not sent$/);
  // A Slack message without a reported state claims nothing; a reported one says exactly that.
  expect([...row("a:1").querySelectorAll(".badge")].map(text)).toEqual(["Slack"]);
  expect([...row("a:2").querySelectorAll(".badge")].map(text)).toEqual(["Slack", "Queued"]);
  expect(text(row("a:2").querySelector("button.chat-quote .chat-quote-text"))).toBe("Thanks, no answer needed");
  expect(row("a:1").querySelector(".chat-quote")).toBeNull();
  expect(row("m:5").querySelector(".chat-chip")!.getAttribute("aria-label")).toBe("Reaction :eyes: · Slack · Delivered");
  expect(text(row("m:9"))).toContain("Shortened here · the full text is in Activity");
  expect(text(row("m:9").querySelector(".cap"))).toMatch(/· Working…$/);
  // Raw history stays out of Chat.
  expect(text(root)).not.toContain("Count the files");
  const [chat, activity] = [...root.querySelectorAll(".seg button")] as HTMLElement[];
  expect(chat.getAttribute("aria-checked")).toBe("true");
  await act(() => activity.click());
  await flush();
  expect(text(root)).toContain("Count the files in ~/projects");
  expect(root.querySelector('[data-key="a:1"]')).toBeNull();
});

test("a source link opens Activity without marking local Chat replies read", async () => {
  const mark = { message_id: 2, action_seq: 0 };
  all = [input(1, "Hi", "replied"), final(2, 1, "Hello.")];
  list(mark);
  expect(attention("default", id)).toBe("unread");
  sourceJump.value = reading(readingKey("default", id));
  try {
    await mount(conv(mark));
  } finally {
    await act(() => { sourceJump.value = null; });
  }
  expect(text(root)).toContain("Count the files in ~/projects");
  expect(chatCalls).toHaveLength(0);
  expect(attention("default", id)).not.toBeNull();
});

test("quiet events add nothing and mark nothing; a local reply event refreshes, renders and is then seen", async () => {
  all = [input(1, "Hi", "replied"), final(2, 1, "Hello.")];
  list();
  await mount(conv({ message_id: 2, action_seq: 0 }));
  expect(attention("default", id)).toBeNull();
  const calls = chatCalls.length;
  // An assistant row and a tool row are internal: no refetch.
  await event("message.appended", { id: 10, role: "assistant" });
  await event("message.appended", { id: 11, role: "tool" });
  expect(chatCalls.length).toBe(calls);
  // Three silent heartbeats: each finish refetches the newest page and finds nothing new.
  for (const h of ["h1", "h2", "h3"]) {
    await event("run.started", { run_id: h });
    await event("child.changed", { child_id: `c-${h}`, status: "completed" });
    await event("run.finished", { run_id: h, status: "completed" });
  }
  expect(keys()).toEqual(["m:1", "f:2"]);
  expect(attention("default", id)).toBeNull();
  // A local reply is unread in the list; the refetch renders it and only then covers it.
  let release!: () => void;
  gate = new Promise((r) => (release = r));
  all.push(action(4, "message", "One more thing.", "local"));
  await event("resident.reply", { run_id: "rx", kind: "message", audience: "local", action_seq: 4 });
  list({ message_id: 0, action_seq: 4 });
  expect(keys()).toEqual(["m:1", "f:2"]);
  expect(attention("default", id)).toBe("unread");
  gate = null;
  release();
  await flush();
  expect(keys()).toEqual(["m:1", "f:2", "a:4"]);
  expect(attention("default", id)).toBeNull();
  // An owner input refetches so it shows without waiting for the run.
  all.push(input(12, "And now?", "running"));
  await event("message.appended", { id: 12, role: "user" });
  expect(keys().at(-1)).toBe("m:12");
});

test("a reply rendered while the window is not focused is seen once it gets the focus", async () => {
  all = [input(1, "Hi", "replied"), final(2, 1, "Hello.")];
  list({ message_id: 2, action_seq: 0 });
  attentive.value = false;
  await mount();
  expect(keys()).toEqual(["m:1", "f:2"]);
  expect(attention("default", id)).toBe("unread");
  await act(() => void (attentive.value = true));
  await flush();
  expect(attention("default", id)).toBeNull();
});

test("a Slack reply never moves the local watermark", async () => {
  list({ message_id: 0, action_seq: 8 });
  expect(attention("default", id)).toBe("unread");
  all = [input(1, "ping", "replied", "slack"), final(2, 1, "pong", "slack"), action(9, "message", "later", "slack")];
  await mount();
  expect(keys()).toEqual(["m:1", "f:2", "a:9"]);
  expect(attention("default", id)).toBe("unread");
});

test("reconnect pages back over a missed burst and merges without holes or duplicates", async () => {
  size = 3;
  all = [1, 3, 5, 7].map((n) => input(n, `in ${n}`, "silent"));
  await mount();
  expect(keys()).toEqual(["m:3", "m:5", "m:7"]);
  // Seven items arrive while disconnected; the newest page alone would leave a hole.
  for (let n = 9; n <= 21; n += 2) all.push(input(n, `in ${n}`, "silent"));
  all[3] = { ...all[3], outcome: "replied" };
  chatCalls = [];
  await emit({ state: "connected" });
  expect(chatCalls).toEqual(["", "i:8", "i:5"]);
  expect(keys()).toEqual(["m:3", "m:5", "m:7", "m:9", "m:11", "m:13", "m:15", "m:17", "m:19", "m:21"]);
  expect(text(row("m:7").querySelector(".cap"))).not.toContain("No reply");
  // Load earlier continues from the cursor of the oldest loaded page.
  await act(() => (root.querySelector(".load-earlier button") as HTMLElement).click());
  await flush();
  expect(chatCalls.at(-1)).toBe("i:1");
  expect(keys()[0]).toBe("m:1");
  expect(root.querySelector(".load-earlier")).toBeNull();
  // A resync event of another profile is not ours.
  chatCalls = [];
  await emit({ profile_id: "other", event: { kind: "resync" } as never });
  expect(chatCalls).toEqual([]);
  await emit({ profile_id: "default", event: { kind: "resync" } as never });
  expect(chatCalls).toEqual([""]);
});

test("a burst of events coalesces into one more read", async () => {
  all = [input(1, "Hi", "running")];
  await mount();
  let release!: () => void;
  gate = new Promise((r) => (release = r));
  chatCalls = [];
  const store = chatStore("default", id);
  const first = refreshChat(store);
  await flush();
  for (let i = 0; i < 5; i++) void refreshChat(store);
  gate = null;
  release();
  await act(() => first);
  await flush();
  expect(chatCalls).toEqual(["", ""]);
});

test("a reply from an earlier generation or another profile is dropped without an error", async () => {
  all = [input(1, "Hi", "replied")];
  const store = chatStore("default", id);
  let release!: () => void;
  gate = new Promise((r) => (release = r));
  const pending = refreshChat(store);
  await flush();
  adopt(++gen);
  gate = null;
  release();
  await pending;
  expect(store.items.value).toEqual([]);
  expect(store.error.value).toBe("");
  // The bridge rejects a reply stamped with another profile as stale.
  const App = window.go!.main.App as unknown as { Chat: ReturnType<typeof vi.fn> };
  App.Chat.mockImplementationOnce(async () => ({ generation: gen, profile_id: "other", data: serve("") }));
  const fresh = chatStore("default", id);
  await refreshChat(fresh);
  expect(fresh.items.value).toEqual([]);
  expect(fresh.error.value).toBe("");
  await refreshChat(fresh);
  expect(fresh.items.value.map((i) => i.key)).toEqual(["m:1"]);
});

const slackBurst = (from: number, n: number) => Array.from({ length: n }, (_, k) => action(from + k, "message", `s${k}`, "slack"));

test("a local reply older than the newest page is seen through the page watermark", async () => {
  size = 50;
  all = [input(1, "Hi", "replied"), final(2, 1, "Hello."), ...slackBurst(10, 60)];
  marks = [{ message_id: 2, action_seq: 0 }];
  list(marks[0]);
  expect(attention("default", id)).toBe("unread");
  await mount();
  expect(keys()).not.toContain("f:2");
  expect(attention("default", id)).toBeNull();
});

test("only the newest page's watermark counts, not one read later with an older page", async () => {
  size = 3;
  all = slackBurst(1, 3);
  await mount();
  all.push(...slackBurst(4, 7));
  // A local reply is recorded between the newest page and the older pages of the catch-up; it is not in the items.
  list({ message_id: 0, action_seq: 20 });
  marks = [{ message_id: 0, action_seq: 3 }, { message_id: 0, action_seq: 20 }];
  chatCalls = [];
  await emit({ state: "connected" });
  expect(chatCalls.length).toBeGreaterThan(1);
  expect(attention("default", id)).toBe("unread");
  list({ message_id: 0, action_seq: 3 });
  expect(attention("default", id)).toBeNull();
});

test("catch-up stops after a bounded number of pages and keeps a fresh window with Load earlier", async () => {
  size = 3;
  all = [1, 3, 5].map((n) => input(n, `in ${n}`, "silent"));
  await mount();
  for (let n = 7; n <= 45; n += 2) all.push(input(n, `in ${n}`, "silent"));
  chatCalls = [];
  await emit({ state: "connected" });
  expect(chatCalls.length).toBe(catchUpPages);
  const window = all.slice(-size * catchUpPages).map((i) => i.key);
  expect(keys()).toEqual(window);
  expect(root.querySelector(".load-earlier")).not.toBeNull();
  await act(() => (root.querySelector(".load-earlier button") as HTMLElement).click());
  await flush();
  expect(keys()).toEqual(all.slice(-size * (catchUpPages + 1)).map((i) => i.key));
});

test("Refresh rereads the newest page for delivery states without an event", async () => {
  all = [input(1, "ping", "replied", "slack"), action(1, "message", "pong", "slack", { target_message_id: 1, delivery: "queued" })];
  await mount();
  expect([...row("a:1").querySelectorAll(".badge")].map(text)).toEqual(["Slack", "Queued"]);
  all[1] = { ...all[1], delivery: "delivered" };
  chatCalls = [];
  await act(() => (root.querySelector('.chat-mode button[aria-label="Refresh chat and delivery states"]') as HTMLElement).click());
  await flush();
  expect(chatCalls).toEqual([""]);
  expect([...row("a:1").querySelectorAll(".badge")].map(text)).toEqual(["Slack", "Delivered"]);
});
