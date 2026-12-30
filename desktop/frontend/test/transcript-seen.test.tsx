// Viewport-based seen reporting for ordinary Transcript conversations (docs/clients.md §12).
import { render } from "preact";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { Conversation, Envelope, RunState, SeenReport } from "../src/bridge/types";
import { closePanel, openPanel } from "../src/panel/state";
import { attentive, section, windowWidth } from "../src/shell/state";
import { attention, reportSeen } from "../src/state/attention";
import { activeProfileId, connection, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, idle, transcript, transcriptEnvelope } from "../src/state/transcript";
import type { TranscriptPage, TranscriptRow, TranscriptSnapshot } from "../src/transcript/completeness";
import { closeReading, reading, readingKey } from "../src/transcript/reading";
import { Transcript } from "../src/transcript/rows";

const makeRow = (id: number, kind: "user" | "assistant" | "step", text: string, extra: Partial<TranscriptRow> = {}): TranscriptRow => ({
  id,
  kind,
  ...(kind === "user" ? { source: { kind: "owner" } } : {}),
  created_at: new Date(Date.UTC(2026, 11, 30, 4, 0, id)).toISOString(),
  text: { text, truncated: false, bytes: text.length },
  ...extra,
});

const convOf = (id: string, newestReply: number, readFrom = 0, extra: Partial<Conversation> = {}): Conversation => ({
  id,
  title: `Synthetic ${id}`,
  origin: "local",
  writable: true,
  model: { provider: "fake", model: "fake-1" },
  active: false,
  attention: newestReply > 0 ? { reply: { message_id: newestReply, action_seq: 0 }, read_from: readFrom } : {},
  ...extra,
});

const flush = async () => {
  await vi.advanceTimersByTimeAsync(20);
  await Promise.resolve();
};

/** Scripted scroller geometry over a mounted <Transcript> DOM. */
function makeViewport(opts: { clientHeight?: number; rowHeights?: Record<number, number>; defaultHeight?: number } = {}) {
  const geo = { clientHeight: opts.clientHeight ?? 300, top: 0, defaultHeight: opts.defaultHeight ?? 100, rowHeights: opts.rowHeights ?? {} };
  let total = 0;
  const scroller = document.createElement("div");
  scroller.className = "scroll transcript-scroll";
  scroller.dataset.scroll = "transcript";
  const content = document.createElement("div");
  content.className = "measure";
  scroller.appendChild(content);
  document.body.appendChild(scroller);

  Object.defineProperties(scroller, {
    scrollHeight: { get: () => total, configurable: true },
    clientHeight: { get: () => geo.clientHeight, configurable: true },
    clientWidth: { get: () => 700, configurable: true },
    scrollTop: {
      get: () => geo.top,
      set: (v: number) => {
        geo.top = Math.max(0, Math.min(v, Math.max(0, total - geo.clientHeight)));
      },
      configurable: true,
    },
  });
  scroller.getBoundingClientRect = () =>
    ({ top: 0, left: 0, right: 700, bottom: geo.clientHeight, width: 700, height: geo.clientHeight, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;
  scroller.scrollTo = ((o: ScrollToOptions) => {
    scroller.scrollTop = o.top ?? 0;
  }) as typeof scroller.scrollTo;

  const layoutRows = () => {
    let y = 0;
    for (const n of content.querySelectorAll<HTMLElement>(".transcript > .item[data-id]")) {
      const id = Number(n.dataset.id ?? 0);
      const h = geo.rowHeights[id] ?? geo.defaultHeight;
      const start = y;
      y += h;
      n.getBoundingClientRect = () =>
        ({ top: start - geo.top, bottom: start + h - geo.top, left: 0, right: 700, width: 700, height: h, x: 0, y: start - geo.top, toJSON: () => ({}) }) as DOMRect;
    }
    total = y;
  };

  const scrollTo = (top: number) => {
    scroller.scrollTop = top;
    scroller.dispatchEvent(new Event("scroll"));
  };

  return { scroller, content, geo, layoutRows, scrollTo };
}

let gen = 1100;
let stopReport: () => void;
let seenCalls: Array<{ profile: string; conv: string; report: SeenReport }> = [];
let rowsByConv: Map<string, TranscriptRow[]>;
let runsByConv: Map<string, RunState[]>;
let contentReply: (mid: number) => Promise<{ field: string; offset: number; text: string; bytes: number }>;
const cleanups: Array<() => void> = [];

beforeEach(() => {
  vi.useFakeTimers();
  adopt(++gen);
  localStorage.clear();
  seenCalls = [];
  rowsByConv = new Map();
  runsByConv = new Map();
  contentReply = async (mid) => ({ field: "text", offset: 0, text: `Full content #${mid}`, bytes: 20 });
  activeProfileId.value = "default";
  connection.value = "connected";
  attentive.value = true;
  section.value = "conversations";
  windowWidth.value = 1280;
  closePanel();

  window.runtime = { EventsOn: () => () => {} } as never;
  window.go = {
    main: {
      App: {
        Seen: async (profile: string, conv: string, report: SeenReport) => {
          seenCalls.push({ profile, conv, report });
          return { generation: generation.value, profile_id: profile, data: {} };
        },
        Content: async (profile: string, _conv: string, mid: number) => ({
          generation: generation.value,
          profile_id: profile,
          data: await contentReply(mid),
        }),
        Context: async (profile: string) => ({ generation: generation.value, profile_id: profile, data: null }),
      },
    },
  } as never;

  configureTranscriptAPI((_p, convId) => ({
    snapshot: async (): Promise<TranscriptSnapshot> => ({
      version: "1",
      conversation: convOf(convId, 0),
      queue: { pending: 0, steer_pending: 0 },
      rows: rowsByConv.get(convId) ?? [],
      runs: runsByConv.get(convId) ?? [],
      has_more: false,
    }),
    before: async (): Promise<TranscriptPage> => ({ conversation_id: convId, rows: [], runs: [], has_more: false }),
    after: async (afterId: number): Promise<TranscriptPage> => {
      const rows = (rowsByConv.get(convId) ?? []).filter((r) => r.id > afterId);
      return { conversation_id: convId, rows, runs: runsByConv.get(convId) ?? [], has_more: false, oldest_id: rows[0]?.id, newest_id: rows.at(-1)?.id };
    },
  }));

  stopReport = reportSeen();
});

afterEach(() => {
  while (cleanups.length) cleanups.pop()!();
  document.body.replaceChildren();
  closePanel();
  stopReport();
  vi.useRealTimers();
});

async function mountTranscript(profileId: string, conv: Conversation, vp: ReturnType<typeof makeViewport>) {
  const key = readingKey(profileId, conv.id);
  const r = reading(key);
  const off = r.attach(vp.scroller, vp.content);
  render(<Transcript store={profileStore(profileId)} conversation={conv} />, vp.content);
  const cleanup = () => {
    render(null, vp.content);
    off();
    closeReading(key);
  };
  cleanups.push(cleanup);
  const store = transcript(profileId, conv.id);
  await flush();
  await idle(store);
  await flush();
  vp.layoutRows();
  r.sync();
  await flush();
  return { r, store, cleanup };
}

test("offscreen reply stays unseen across refocus; sustained scroll coalesces and flushes on leave", async () => {
  const convId = "c-offscreen";
  rowsByConv.set(convId, Array.from({ length: 10 }, (_, i) => makeRow(i + 1, i % 2 === 0 ? "user" : "assistant", `Msg #${i + 1}`)));
  const c = convOf(convId, 10, 9);
  profileStore("default").conversations.value = [c];

  const vp = makeViewport({ clientHeight: 300, defaultHeight: 100 });
  const { r, store } = await mountTranscript("default", c, vp);
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 10 });

  // Scroll up to top (reading mode) and settle.
  r.read();
  vp.scrollTo(0);
  await vi.advanceTimersByTimeAsync(200);
  seenCalls.length = 0;

  // Offscreen reply #11 arrives.
  rowsByConv.get(convId)!.push(makeRow(11, "assistant", "Offscreen reply"));
  profileStore("default").conversations.value = [convOf(convId, 11, 10)];
  transcriptEnvelope({
    generation: generation.value,
    profile_id: "default",
    event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: convId, kind: "message.appended", payload: { id: 11, role: "assistant" } },
  } as Envelope);
  await idle(store);
  await flush();
  vp.layoutRows();
  r.sync();
  await flush();
  expect(seenCalls).toHaveLength(0);
  expect(attention("default", convId)).toBe("unread");

  // Refocus while still scrolled up does not advance.
  attentive.value = false;
  await flush();
  attentive.value = true;
  await flush();
  expect(seenCalls).toHaveLength(0);

  // Sustained scroll across many rows coalesces (including a sync() mid-scroll) into one report on settle.
  await vi.advanceTimersByTimeAsync(800); // past gestureMs so scroll stays in reading mode
  for (const y of [100, 300, 500, 800]) {
    vp.scrollTo(y);
    r.sync();
    await vi.advanceTimersByTimeAsync(50);
  }
  expect(seenCalls).toHaveLength(0);
  await vi.advanceTimersByTimeAsync(160);
  expect(seenCalls).toEqual([{ profile: "default", conv: convId, report: { message_id: 11 } }]);
  expect(attention("default", convId)).toBeNull();
});

test("continuous scroll passing an answer with tall owner content below reports it on settle/follow; never-visible above stays unread", async () => {
  const convId = "c-pass-through";
  rowsByConv.set(convId, [
    makeRow(1, "user", "Prompt"),
    makeRow(2, "assistant", "Short unread answer"),
    makeRow(3, "user", "Tall owner follow-up"),
  ]);
  const c = convOf(convId, 2, 1);
  profileStore("default").conversations.value = [c];

  // Start unfocused at the bottom so #2 is already above the viewport (y=100..200, viewport y=300..600).
  attentive.value = false;
  const vp = makeViewport({ clientHeight: 300, rowHeights: { 1: 100, 2: 100, 3: 400 } });
  const { r } = await mountTranscript("default", c, vp);
  expect(seenCalls).toHaveLength(0);

  // Refocusing while #2 is already above the viewport must NOT infer #2 was seen.
  attentive.value = true;
  await flush();
  expect(seenCalls).toHaveLength(0);
  expect(attention("default", convId)).toBe("unread");

  // Scroll up above #2, then scroll continuously past #2 down to the bottom (#3 fills viewport, #2 ends above).
  r.read();
  vp.scrollTo(0); // #2 bottom at y=200 (in view) -> sampled on scroll, NOT sent yet
  await vi.advanceTimersByTimeAsync(50);
  expect(seenCalls).toHaveLength(0);

  // Scroll down to bottom where #2 is above viewport (bottom=-100) and only owner row #3 is visible.
  vp.scrollTo(300); // hits follow() -> flushes sampled #2!
  await flush();
  expect(seenCalls).toEqual([{ profile: "default", conv: convId, report: { message_id: 2 } }]);
  expect(attention("default", convId)).toBeNull();
});

test("leaving before scroll settle flushes the last seen answer", async () => {
  const convId = "c-leave";
  rowsByConv.set(convId, Array.from({ length: 10 }, (_, i) => makeRow(i + 1, i % 2 === 0 ? "user" : "assistant", `Msg #${i + 1}`)));
  const c = convOf(convId, 10, 2);
  profileStore("default").conversations.value = [c];

  reading(readingKey("default", convId)).startAt(2);
  const vp = makeViewport({ clientHeight: 300, defaultHeight: 100 });
  const { cleanup } = await mountTranscript("default", c, vp);
  seenCalls.length = 0;

  vp.scrollTo(500); // row #8 at bottom of viewport (still in reading mode, settle timer pending)
  expect(seenCalls).toHaveLength(0);
  // Leave immediately before the 150ms settle timer fires.
  cleanup();
  await flush();
  expect(seenCalls).toEqual([{ profile: "default", conv: convId, report: { message_id: 8 } }]);
});

test("control: following at bottom reports immediately; Resident Transcript never reports", async () => {
  const convId = "c-follow";
  rowsByConv.set(convId, [makeRow(1, "user", "Hi"), makeRow(2, "assistant", "Hello")]);
  const c = convOf(convId, 2, 1);
  profileStore("default").conversations.value = [c];

  const vp = makeViewport({ clientHeight: 300, defaultHeight: 100 });
  const { r, store } = await mountTranscript("default", c, vp);
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 2 });

  rowsByConv.get(convId)!.push(makeRow(3, "assistant", "Reply at bottom"));
  profileStore("default").conversations.value = [convOf(convId, 3, 2)];
  transcriptEnvelope({
    generation: generation.value,
    profile_id: "default",
    event: { seq: 2, cursor: "2", profile_id: "default", conversation_id: convId, kind: "message.appended", payload: { id: 3, role: "assistant" } },
  } as Envelope);
  await idle(store);
  await flush();
  vp.layoutRows();
  r.sync();
  await flush();
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 3 });

  seenCalls.length = 0;
  const resId = "c-resident";
  rowsByConv.set(resId, [makeRow(1, "user", "Hi"), makeRow(2, "assistant", "Activity")]);
  const resConv = convOf(resId, 2, 1, { resident: { mode: "on", epoch: 1, local_reply: { message_id: 2, action_seq: 0 } } });
  profileStore("default").conversations.value = [resConv];
  await mountTranscript("default", resConv, makeViewport({ clientHeight: 300, defaultHeight: 100 }));
  expect(seenCalls).toHaveLength(0);
});

test("opening at read_from and tall replies wait until answer end enters view (scroll or resize)", async () => {
  const convId = "c-tall";
  rowsByConv.set(convId, [makeRow(1, "user", "Explain"), makeRow(2, "assistant", "Very tall answer")]);
  const c = convOf(convId, 2, 1);
  profileStore("default").conversations.value = [c];

  reading(readingKey("default", convId)).startAt(1);
  const vp = makeViewport({ clientHeight: 300, rowHeights: { 1: 100, 2: 900 } });
  const { r } = await mountTranscript("default", c, vp);
  expect(seenCalls).toHaveLength(0);
  expect(attention("default", convId)).toBe("unread");

  // Slight resize still leaves end below viewport.
  vp.geo.clientHeight = 400;
  vp.layoutRows();
  r.sync();
  await flush();
  expect(seenCalls).toHaveLength(0);

  // Resize tall enough to reveal end advances without scrolling or new messages.
  vp.geo.clientHeight = 1100;
  vp.layoutRows();
  r.sync();
  await flush();
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 2 });
  expect(attention("default", convId)).toBeNull();
});

test("truncated preview does not mark seen until Load full succeeds (even with no size change); later answer covers earlier preview", async () => {
  const convId = "c-preview";
  rowsByConv.set(convId, [
    makeRow(1, "user", "Ask"),
    makeRow(2, "assistant", "Clipped preview...", { text: { text: "Clipped preview...", truncated: true, bytes: 22000 } }),
  ]);
  const c = convOf(convId, 2, 1);
  profileStore("default").conversations.value = [c];

  let failLoad = true;
  contentReply = async () => {
    if (failLoad) throw { code: "internal", message: "boom" };
    return { field: "text", offset: 0, text: "Full text (same height)", bytes: 22000 };
  };

  const vp = makeViewport({ clientHeight: 300, defaultHeight: 100 });
  await mountTranscript("default", c, vp);
  expect(seenCalls).toHaveLength(0);
  expect(attention("default", convId)).toBe("unread");

  // Failed Load full must NOT mark seen.
  const btn = () => vp.content.querySelector<HTMLButtonElement>(".preview-notice button")!;
  btn().click();
  await flush();
  expect(seenCalls).toHaveLength(0);

  // Successful Load full rechecks even without a ResizeObserver/size change.
  failLoad = false;
  btn().click();
  await flush();
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 2 });
  expect(attention("default", convId)).toBeNull();

  // Monotone watermark: a later complete answer (#4) covers an earlier unexpanded preview (#3);
  // plain owner messages (#5) and collapsed steps (#6..#8) do not count as answers themselves.
  const conv2 = "c-monotone";
  rowsByConv.set(conv2, [
    makeRow(3, "assistant", "Old preview", { text: { text: "Old preview", truncated: true, bytes: 20000 } }),
    makeRow(4, "assistant", "Later full answer"),
    makeRow(5, "user", "Owner follow-up"),
    makeRow(6, "step", "", { run_id: "r1", step: { call_id: "c1", tool_name: "python_repl", code: { text: "1", truncated: false, bytes: 1 }, status: "ok" } }),
    makeRow(7, "step", "", { run_id: "r1", step: { call_id: "c2", tool_name: "python_repl", code: { text: "2", truncated: false, bytes: 1 }, status: "ok" } }),
    makeRow(8, "step", "", { run_id: "r1", step: { call_id: "c3", tool_name: "python_repl", code: { text: "3", truncated: false, bytes: 1 }, status: "ok" } }),
  ]);
  runsByConv.set(conv2, [{ id: "r1", status: "completed" }]);
  const c2 = convOf(conv2, 4, 2);
  profileStore("default").conversations.value = [c2];
  seenCalls.length = 0;

  await mountTranscript("default", c2, makeViewport({ clientHeight: 400, defaultHeight: 100 }));
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 4 });
});

test("active modal and overlay side panel block seen until dismissed; inert closing copy does not block", async () => {
  const convId = "c-modal";
  rowsByConv.set(convId, [makeRow(1, "user", "Hi"), makeRow(2, "assistant", "Done")]);
  const c = convOf(convId, 2, 1);
  profileStore("default").conversations.value = [c];

  // Active modal covers conversation.
  const modal = document.createElement("div");
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  document.body.appendChild(modal);

  await mountTranscript("default", c, makeViewport({ clientHeight: 300, defaultHeight: 100 }));
  expect(seenCalls).toHaveLength(0);

  // Turning modal into an inert closing copy (leave.ts) counts as dismissed and rechecks.
  modal.setAttribute("inert", "");
  await flush();
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 2 });
  modal.remove();

  // Overlay side panel blocks until closed.
  const conv2 = "c-overlay";
  rowsByConv.set(conv2, [makeRow(1, "user", "Hi"), makeRow(2, "assistant", "Covered")]);
  const c2 = convOf(conv2, 2, 1);
  profileStore("default").conversations.value = [c2];
  seenCalls.length = 0;
  windowWidth.value = 600;
  openPanel({ kind: "run", conversationId: conv2, runId: "r1" });

  await mountTranscript("default", c2, makeViewport({ clientHeight: 300, defaultHeight: 100 }));
  expect(seenCalls).toHaveLength(0);
  closePanel();
  await flush();
  expect(seenCalls.at(-1)?.report).toEqual({ message_id: 2 });
});
