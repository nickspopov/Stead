// Resident chat media: attachments on inputs and finals through the Activity
// thumbnails, reactions as chips on their target input (grouped, with a delivery
// state only when not delivered), the fallback row for an unloaded target, and
// the seen mark for a reaction shown only as a chip.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { ChatItem, ChatPage, Conversation, Envelope, Info } from "../src/bridge/types";
import { dropEvent, installMedia } from "../src/media";
import { info } from "../src/shell/data";
import { attentive } from "../src/shell/state";
import { attention } from "../src/state/attention";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import type { TranscriptPage, TranscriptSnapshot } from "../src/transcript/completeness";
import { ResidentChat } from "../src/transcript/resident";
import { setResidentView } from "../src/transcript/resident-mode";
import type { Attachment } from "../src/transcript/step";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const id = "c0ffee00000000000000000000000019";
const conv = (local = { message_id: 0, action_seq: 0 }): Conversation =>
  ({ id, title: "Resident", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false, resident: { mode: "on", epoch: 1, local_reply: local } }) as Conversation;
const txt = (text: string) => ({ text, bytes: text.length, truncated: false });
const at = (m: number) => new Date(Date.UTC(2026, 11, 15, 10, m)).toISOString();
const image = (index: number): Attachment => ({ index, kind: "image", mime: "image/png", bytes: 2048 });
const file = (index: number, name: string): Attachment => ({ index, kind: "file", mime: "application/pdf", bytes: 4096, name });

const input = (n: number, text: string, extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `m:${n}`, kind: "input", audience: "local", run_id: `r${n}`, message_id: n, text: txt(text), source: { kind: "owner", via: "local" }, outcome: "replied", created_at: at(n), ...extra,
});
const slackInput = (n: number, text: string, extra: Partial<ChatItem> = {}) => input(n, text, { audience: "slack", source: { kind: "owner", via: "slack" }, ...extra });
const final = (n: number, target: number, text: string, extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `f:${n}`, kind: "final", audience: "local", run_id: `r${target}`, message_id: n, target_message_id: target, text: txt(text), created_at: at(n), ...extra,
});
const reaction = (seq: number, target: number, name: string, extra: Partial<ChatItem> = {}): ChatItem => ({
  key: `a:${seq}`, kind: "reaction", audience: "local", run_id: "rx", action_seq: seq, action_id: `resident/rx/call/${seq}`, target_message_id: target, text: txt(name), created_at: at(40 + seq), ...extra,
});

let all: ChatItem[];
let size: number;
let listeners: ((e: Envelope) => void)[];
let root: HTMLElement;
let uninstall: () => void;
let gen = 40;

function serve(before: string): ChatPage {
  const end = before ? Number(before) : all.length;
  const start = Math.max(0, end - size);
  return { conversation_id: id, items: all.slice(start, end), has_more: start > 0, ...(start > 0 ? { next_before: String(start) } : {}), local_reply: { message_id: 0, action_seq: 0 } };
}

beforeEach(() => {
  gen++;
  adopt(gen);
  all = [];
  size = 50;
  listeners = [];
  attentive.value = true;
  setResidentView("default", id, "chat");
  info.value = fixture("info") as Info;
  profiles.value = [{ id: "default", name: "Atlas" }];
  window.runtime = {
    EventsOn: (name: string, f: (e: Envelope) => void) => {
      if (name === dropEvent) return () => {};
      listeners.push(f);
      return () => (listeners = listeners.filter((l) => l !== f));
    },
  };
  const App = {
    Chat: vi.fn(async (p: string, _c: string, before: string) => ({ generation: generation.value, profile_id: p, data: structuredClone(serve(before)) })),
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
  uninstall = installMedia();
});

afterEach(() => {
  render(null, root);
  root.remove();
  uninstall();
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

const keys = () => [...root.querySelectorAll(".item[data-key]")].map((n) => (n as HTMLElement).dataset.key);
const row = (key: string) => root.querySelector(`.item[data-key="${key}"]`)!;
const text = (el: Element | null) => (el?.textContent ?? "").replace(/\s+/g, " ").trim();
const srcs = (el: Element) => [...el.querySelectorAll(".attachments img")].map((i) => i.getAttribute("src"));
const media = (message: number, index: number) => `/media/${gen}/default/conversations/${id}/messages/${message}/attachments/${index}`;
const chips = (key: string) => [...row(key).querySelectorAll(".chat-chip")].map((c) => ({ text: text(c), label: c.getAttribute("aria-label") }));

test("attachments show on inputs and finals with the Activity thumbnails; attachment-only inputs have no bubble", async () => {
  all = [
    input(1, "", { attachments: [image(0)] }),
    slackInput(2, "", { attachments: [image(0), image(1)] }),
    input(3, "Here is the spec and a sketch.", { attachments: [file(0, "spec.pdf"), image(1)] }),
    final(4, 3, "This is the chart.", { attachments: [image(0)] }),
    input(5, "No files"),
  ];
  await mount();
  expect(keys()).toEqual(["m:1", "m:2", "m:3", "f:4", "m:5"]);
  // Attachment-only: the thumbnails and the caption, no empty bubble and no placeholder text.
  expect(row("m:1").querySelector(".bubble")).toBeNull();
  expect(srcs(row("m:1"))).toEqual([media(1, 0)]);
  expect(text(row("m:1"))).toMatch(/^\d\d:\d\d$/);
  expect(srcs(row("m:2"))).toEqual([media(2, 0), media(2, 1)]);
  expect(text(row("m:2").querySelector(".cap"))).toMatch(/^via Slack · \d\d:\d\d$/);
  // Mixed: the text, then the attachments.
  const owner = row("m:3").querySelector(".owner")!;
  expect([...owner.children].map((c) => c.className)).toEqual(["bubble", "attachments", "cap"]);
  expect(text(owner.querySelector(".file-name"))).toBe("spec.pdf");
  expect(srcs(row("m:3"))).toEqual([media(3, 1)]);
  expect(srcs(row("f:4").querySelector(".agent-msg")!)).toEqual([media(4, 0)]);
  expect(row("m:5").querySelector(".attachments")).toBeNull();
  // The same lightbox as Activity.
  await act(() => (row("f:4").querySelector(".media-thumb") as HTMLElement).click());
  expect(document.querySelector(".lightbox")).not.toBeNull();
  await act(() => void document.querySelector(".lightbox")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
});

test("reactions show as chips on their input, grouped per emoji, with a state only when not delivered", async () => {
  all = [
    slackInput(1, "Ship it?"),
    input(2, "And this?"),
    reaction(1, 1, "+1", { emoji: "👍", audience: "slack", delivery: "delivered" }),
    reaction(2, 1, "eyes", { emoji: "👀", audience: "slack", delivery: "queued" }),
    reaction(3, 1, "partyparrot", { audience: "slack" }),
    reaction(4, 2, "+1", { emoji: "👍" }),
    reaction(5, 2, "+1", { emoji: "👍" }),
    reaction(6, 1, "rocket", { emoji: "🚀", audience: "slack", delivery: "queued" }),
    reaction(7, 1, "rocket", { emoji: "🚀", audience: "slack", delivery: "rejected" }),
    reaction(8, 1, "rocket", { emoji: "🚀", audience: "slack", delivery: "delivered" }),
  ];
  await mount();
  expect(keys()).toEqual(["m:1", "m:2"]);
  expect(chips("m:1")).toEqual([
    { text: "👍", label: "Reaction 👍 · Slack · Delivered" },
    { text: "👀Queued", label: "Reaction 👀 · Slack · Queued" },
    { text: ":partyparrot:Delivery unknown", label: "Reaction :partyparrot: · Slack · Delivery unknown" },
    { text: "🚀3QueuedRejected", label: "3 reactions 🚀 · Slack · Queued; Slack · Rejected; Slack · Delivered" },
  ]);
  expect(chips("m:2")).toEqual([{ text: "👍2", label: "2 reactions 👍" }]);
  expect(row("m:1").querySelector(".chat-chip .badge.err, .chat-chip .badge.warn")).not.toBeNull();
  // Under the bubble, above the caption; chips are not focus stops.
  expect([...row("m:2").querySelector(".owner")!.children].map((c) => c.className)).toEqual(["bubble", "chat-chips", "cap"]);
  expect(root.querySelectorAll(".chat-chips button, .chat-chips [tabindex]")).toHaveLength(0);
});

test("a reaction to an unloaded input keeps a row until Load earlier brings the input", async () => {
  size = 3;
  all = [input(1, "Old question"), input(3, "Next"), input(5, "Latest"), reaction(1, 1, "+1", { emoji: "👍", audience: "slack", delivery: "sending" })];
  await mount();
  expect(keys()).toEqual(["m:3", "m:5", "a:1"]);
  expect(text(row("a:1"))).toMatch(/^Reacted 👍 to an earlier messageSlackSending· \d\d:\d\d$/);
  await act(() => (root.querySelector(".load-earlier button") as HTMLElement).click());
  await flush();
  expect(keys()).toEqual(["m:1", "m:3", "m:5"]);
  expect(chips("m:1")).toEqual([{ text: "👍Sending", label: "Reaction 👍 · Slack · Sending" }]);
});

test("a local reaction shown only as a chip is seen; a late one keeps focus where it is", async () => {
  const mark = { message_id: 0, action_seq: 4 };
  all = [input(1, "Done?", { attachments: [image(0)] }), reaction(4, 1, "white_check_mark", { emoji: "✅" })];
  const list = (reply: typeof mark) => (profileStore("default").conversations.value = [{ ...conv(reply), attention: { reply } }]);
  list(mark);
  expect(attention("default", id)).toBe("unread");
  await mount(conv(mark));
  expect(keys()).toEqual(["m:1"]);
  expect(chips("m:1")).toEqual([{ text: "✅", label: "Reaction ✅" }]);
  expect(attention("default", id)).toBeNull();
  const thumb = row("m:1").querySelector<HTMLElement>(".media-thumb")!;
  thumb.focus();
  all.push(reaction(6, 1, "eyes", { emoji: "👀" }));
  const e = { seq: 2, cursor: "", profile_id: "default", conversation_id: id, kind: "resident.reply", payload: { run_id: "rx", kind: "reaction", audience: "local", action_seq: 6 } } as never;
  list({ message_id: 0, action_seq: 6 });
  listeners.forEach((l) => l({ generation: gen, profile_id: "default", event: e } as Envelope));
  await flush();
  expect(chips("m:1").map((c) => c.text)).toEqual(["✅", "👀"]);
  expect(document.activeElement).toBe(thumb);
  expect(attention("default", id)).toBeNull();
});
