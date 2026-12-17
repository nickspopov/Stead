// Reply in an ordinary conversation: agent prose offers Reply (hover, focus,
// touch), only in a writable ordinary root whose daemon links replies; Reply
// quotes the message in the composer; an owner row shows the quote it replies
// to, which opens the original, or a note when the original is gone.
import { signal } from "@preact/signals";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation, Info } from "../src/bridge/types";
import { replyRequest } from "../src/composer/reply";
import { info } from "../src/shell/data";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, type TranscriptStore } from "../src/state/transcript";
import type { Item, TranscriptPage, TranscriptRow, TranscriptSnapshot } from "../src/transcript/completeness";
import { Transcript, TranscriptView } from "../src/transcript/rows";

const revealed = vi.hoisted(() => [] as [number, string | undefined][]);
vi.mock("../src/palette/palette", () => ({ reveal: (id: number, conversationId?: string) => void revealed.push([id, conversationId]) }));

const base: Conversation = { id: "c1", title: "inbox", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false };
const text = (t: string) => ({ text: t, bytes: t.length });
const rows: TranscriptRow[] = [
  { id: 1, kind: "user", source: { kind: "owner", via: "local" }, run_id: "r1", text: text("Which plan?") },
  { id: 2, kind: "assistant", run_id: "r1", text: text("Plan B is\ncheaper.") },
  { id: 3, kind: "step", run_id: "r1", step: { call_id: "c1", tool_name: "python_repl", code: text("1"), status: "ok" } as never },
  { id: 5, kind: "assistant", run_id: "r1", text: text("It also ships sooner.") },
  { id: 6, kind: "user", source: { kind: "owner", via: "local", reply_to: "m:2" }, run_id: "r2", text: text("Take B."), quote: { key: "m:2", author: "agent", text: "Plan B is cheaper." } },
  { id: 7, kind: "user", source: { kind: "owner", via: "local", reply_to: "m:99" }, run_id: "r3", text: text("And that?"), quote: { key: "m:99", author: "agent", text: "", missing: true } },
];
const items = (list: TranscriptRow[]): Item[] => list.map((row) => ({ kind: "row", key: row.step ? "s:" + row.step.call_id : "m:" + row.id, order: row.id, row }));

function fakeStore(list: Item[]): TranscriptStore {
  return {
    generation: 1, profileId: "default", conversationId: "c1", items: signal(list), runs: signal(new Map()), previews: signal(new Map()),
    durations: signal(new Map()), olderMore: signal(false), loaded: signal(true), error: signal(""), newest: signal(0),
  } as unknown as TranscriptStore;
}

let root: HTMLElement;
beforeEach(() => {
  revealed.length = 0;
  replyRequest.value = null;
  profiles.value = [{ id: "default", name: "Ada" }];
  info.value = { capabilities: ["input.reply_to"] } as unknown as Info;
  window.runtime = { EventsOn: () => () => {} };
  root = document.createElement("div");
  document.body.appendChild(root);
});
afterEach(() => {
  render(null, root);
  root.remove();
});

async function mount(node: preact.ComponentChild) {
  await act(() => void render(node, root));
  for (let i = 0; i < 5; i++) await act(() => Promise.resolve());
}
const item = (id: number) => root.querySelector(`.item[data-id="${id}"]`)!;
const replyButtons = () => Array.from(root.querySelectorAll<HTMLButtonElement>('button[aria-label="Reply"]'));

test("every agent prose row offers Reply; it quotes the message in the composer", async () => {
  await mount(<TranscriptView store={fakeStore(items(rows))} agentName="Ada" summaryThrough={0} replies />);
  expect(item(2).querySelector('.msg-head button[aria-label="Reply"]')).not.toBeNull();
  // A later prose row of the same run has no head: its Reply floats at its top right.
  const later = item(5).querySelector<HTMLButtonElement>('button[aria-label="Reply"]')!;
  expect(later.classList.contains("float")).toBe(true);
  expect(item(5).querySelector(".agent-msg")!.classList.contains("float-reply")).toBe(true);
  expect(replyButtons()).toHaveLength(2);
  expect(item(1).querySelector('button[aria-label="Reply"]')).toBeNull();
  await act(() => item(2).querySelector<HTMLButtonElement>('button[aria-label="Reply"]')!.click());
  expect(replyRequest.value).toEqual({ profileId: "default", conversationId: "c1", reply: { key: "m:2", text: "Plan B is cheaper.", audience: "local" } });
});

test("an owner reply shows its quote above the bubble and opens the original; a gone original is a note", async () => {
  await mount(<TranscriptView store={fakeStore(items(rows))} agentName="Ada" summaryThrough={0} />);
  expect(replyButtons()).toHaveLength(0);
  const quote = item(6).querySelector<HTMLButtonElement>("button.chat-quote")!;
  expect(quote.nextElementSibling!.classList.contains("bubble")).toBe(true);
  expect(quote.querySelector(".chat-quote-who")!.textContent).toBe("Ada");
  expect(quote.querySelector(".chat-quote-text")!.textContent).toBe("Plan B is cheaper.");
  await act(() => quote.click());
  expect(revealed).toEqual([[2, "c1"]]);
  expect(item(7).querySelector("button.chat-quote")).toBeNull();
  expect(item(7).querySelector(".reply-missing")!.textContent).toBe("In reply to an earlier message");
  expect(item(1).querySelector(".chat-quote,.reply-missing")).toBeNull();
});

test("Reply shows only in a writable ordinary root whose daemon has input.reply_to", async () => {
  const snapshot = (conversation: Conversation): TranscriptSnapshot =>
    ({ version: "1", conversation, queue: { pending: 0, steer_pending: 0 }, rows, has_more: false, runs: [] }) as unknown as TranscriptSnapshot;
  const cases: [string, Conversation, string[], number][] = [
    ["ordinary", base, ["input.reply_to"], 2],
    ["old daemon", base, [], 0],
    ["read-only", { ...base, writable: false }, ["input.reply_to"], 0],
    ["child", { ...base, parent_id: "p1" }, ["input.reply_to"], 0],
    ["archive", { ...base, origin: "archive" as Conversation["origin"] }, ["input.reply_to"], 0],
    ["Resident", { ...base, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }, ["input.reply_to"], 0],
  ];
  for (const [i, [name, conversation, capabilities, want]] of cases.entries()) {
    const id = `c${i + 10}`;
    const conv = { ...conversation, id };
    info.value = { capabilities } as unknown as Info;
    configureTranscriptAPI(() => ({
      snapshot: () => Promise.resolve(snapshot(conv)),
      before: () => Promise.resolve({ conversation_id: id, rows: [], has_more: false, runs: [] } as TranscriptPage),
      after: () => Promise.resolve({ conversation_id: id, rows: [], has_more: false, runs: [] } as TranscriptPage),
    }));
    await mount(<Transcript store={profileStore("default")} conversation={conv} />);
    expect([name, replyButtons().length]).toEqual([name, want]);
    render(null, root);
  }
});
