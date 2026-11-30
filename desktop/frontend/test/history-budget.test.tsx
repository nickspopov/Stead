// F1 / review B4: a short rendered transcript backed by more rows than the
// trim budget must not keep loading and trimming the same pages (spec §5.4 decision 10).
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Info } from "../src/bridge/types";
import { info } from "../src/shell/data";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, transcript } from "../src/state/transcript";
import type { TranscriptPage, TranscriptRow, TranscriptSnapshot } from "../src/transcript/completeness";
import { reading, readingKey } from "../src/transcript/reading";
import { maxMounted, Transcript } from "../src/transcript/rows";

const convId = "c-budget";
const conv: Conversation = { id: convId, title: "budget", origin: "local", writable: true, model: { provider: "anthropic", model: "m" }, active: false };
const all: TranscriptRow[] = Array.from({ length: 552 }, (_, i) => ({ id: i + 1, kind: i % 2 ? "assistant" : "user", text: { text: `row ${i + 1}`, bytes: 8 } }));
const page = (rows: TranscriptRow[], more: boolean): TranscriptPage => ({
  conversation_id: convId,
  rows,
  has_more: more,
  runs: [],
  ...(rows.length ? { oldest_id: rows[0].id, newest_id: rows[rows.length - 1].id } : {}),
});

let gen = 100;
let root: HTMLElement;
let before: ReturnType<typeof vi.fn<(id: number, limit: number) => Promise<TranscriptPage>>>;

beforeEach(() => {
  gen++;
  adopt(gen);
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: {} as Record<string, (...args: unknown[]) => Promise<unknown>> } };
  info.value = { capabilities: [] } as unknown as Info;
  profiles.value = [{ id: "default", name: "Stead" }];
  before = vi.fn((id: number, limit: number) => {
    const older = all.filter((r) => r.id < id);
    return Promise.resolve(page(older.slice(-limit), older.length > limit));
  });
  configureTranscriptAPI(() => ({
    snapshot: (limit) => Promise.resolve({ version: "1", conversation: conv, queue: { pending: 0, steer_pending: 0 }, rows: all.slice(-limit), has_more: true, runs: [] } as TranscriptSnapshot),
    before,
    after: () => Promise.resolve(page([], false)),
  }));
  // A scroller whose content never fills the viewport: every render is "near the top".
  root = document.createElement("div");
  Object.defineProperties(root, { clientHeight: { value: 800 }, scrollHeight: { value: 300 }, scrollTop: { value: 0, writable: true } });
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function settle() {
  for (let round = 0; round < 40; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

test("FOLLOWING: automatic loading stops at the trim budget and requests settle", async () => {
  const r = reading(readingKey("default", convId));
  const off = r.attach(root, root);
  await act(() => {
    render(<Transcript store={profileStore("default")} conversation={conv} />, root);
  });
  await settle();
  const calls = before.mock.calls.length;
  const cursors = before.mock.calls.map((c) => c[0]);
  expect(new Set(cursors).size).toBe(cursors.length); // no page is fetched twice
  expect(transcript("default", convId).items.value.length).toBeLessThanOrEqual(maxMounted);
  expect(transcript("default", convId).items.value.length).toBeGreaterThanOrEqual(maxMounted - 50);
  await settle();
  expect(before.mock.calls.length).toBe(calls);
  // The reader pages past the budget on intent; the requested rows are not trimmed away.
  await act(() => {
    root.dispatchEvent(new WheelEvent("wheel", { deltaY: -120 }));
  });
  await settle();
  expect(r.mode.value).toBe("reading");
  expect(before.mock.calls.length).toBe(calls + 1);
  expect(transcript("default", convId).items.value.length).toBeGreaterThan(maxMounted);
  off();
});
