// Transcript store per (connection generation, profile id, conversation id).
// It owns the keyed rows of one conversation, its run summaries and live tool
// previews, and serialises every read through one drain loop so a burst of
// events costs a few history?after= pages, never a duplicate row.

import { signal, type Signal } from "@preact/signals";
import { generation } from "../bridge/events";
import { isStale } from "../bridge/wails";
import type { ApiError, Envelope, RunState } from "../bridge/types";
import {
  backfill,
  catchUp,
  emptyBook,
  gapItem,
  mergeRows,
  pageRows,
  read,
  resync,
  sorted,
  type Book,
  type GapItem,
  type Item,
  type Sink,
  type TranscriptAPI,
  type TranscriptRow,
} from "../transcript/completeness";
import { applyTool, dropCommitted, dropRun, type Previews } from "../transcript/previews";

export interface TranscriptStore {
  readonly generation: number;
  readonly profileId: string;
  readonly conversationId: string;
  /** Rows and gap markers, ordered by the smallest message id of each item. */
  items: Signal<Item[]>;
  runs: Signal<ReadonlyMap<string, RunState>>;
  previews: Signal<Previews>;
  /** tool.finished durations by call_id, for steps whose committed duration_ms is absent. */
  durations: Signal<ReadonlyMap<string, number>>;
  /** Rows older than the oldest loaded row exist ("Load earlier"). */
  olderMore: Signal<boolean>;
  loaded: Signal<boolean>;
  error: Signal<string>;
  /** Highest committed message id read (what the page reports as shown). */
  newest: Signal<number>;
}

interface Internal extends TranscriptStore {
  api: TranscriptAPI;
  book: Book;
  want: { resync: boolean; catchUp: boolean };
  draining: boolean;
  done: Promise<void>;
  finishedRuns: Set<string>;
  earlier: Promise<void> | null;
}

type Factory = (profileId: string, conversationId: string) => TranscriptAPI;

let factory: Factory | null = null;
let stores = new Map<string, Internal>();
let storesGeneration = -1;

/** configureTranscriptAPI binds the reads (bridge Snapshot/History/HistoryAfter) once at boot. */
export function configureTranscriptAPI(f: Factory): void {
  factory = f;
}

const gone = { code: "gone", message: "transcript store of an earlier connection", retryable: false };

function current(s: Internal): boolean {
  return s.generation === generation.value && stores.get(s.profileId + "/" + s.conversationId) === s;
}

/** transcript returns the store of a conversation for the current generation. */
export function transcript(profileId: string, conversationId: string): TranscriptStore {
  if (storesGeneration !== generation.value) {
    stores = new Map();
    storesGeneration = generation.value;
  }
  const key = profileId + "/" + conversationId;
  let s = stores.get(key);
  if (!s) {
    if (!factory) {
      throw new Error("configureTranscriptAPI was not called");
    }
    s = {
      generation: storesGeneration,
      profileId,
      conversationId,
      items: signal([]),
      runs: signal(new Map()),
      previews: signal(new Map()),
      durations: signal(new Map()),
      olderMore: signal(false),
      loaded: signal(false),
      error: signal(""),
      newest: signal(0),
      api: factory(profileId, conversationId),
      book: emptyBook(),
      want: { resync: false, catchUp: false },
      draining: false,
      done: Promise.resolve(),
      finishedRuns: new Set(),
      earlier: null,
    };
    stores.set(key, s);
  }
  return s;
}

function publish(s: Internal): void {
  s.items.value = sorted(s.book);
  s.newest.value = s.book.newest;
  prune(s);
}

/** prune drops previews whose committed step has its result. */
function prune(s: Internal): void {
  const committed = new Set<string>();
  for (const item of s.book.items.values()) {
    if (item.kind === "row" && item.row.step?.result_message_id) {
      committed.add(item.row.step.call_id);
    }
  }
  const next = dropCommitted(s.previews.value, (id) => committed.has(id));
  if (next) {
    s.previews.value = next;
  }
}

function sink(s: Internal): Sink & { gap(item: GapItem): void } {
  return {
    check() {
      if (!current(s)) {
        throw gone;
      }
    },
    page(rows: TranscriptRow[], runs: RunState[]) {
      if (runs.length) {
        const next = new Map(s.runs.value);
        runs.forEach((r) => next.set(r.id, r));
        s.runs.value = next;
      }
      if (mergeRows(s.book, rows)) {
        publish(s);
      }
    },
    gap(item: GapItem) {
      s.book.items.set(item.key, item);
      publish(s);
    },
  };
}

function fail(s: Internal, err: unknown): void {
  if (err === gone || isStale(err)) {
    return;
  }
  s.error.value = (err as ApiError).message ?? String(err);
}

async function drain(s: Internal): Promise<void> {
  try {
    while (s.want.resync || s.want.catchUp) {
      const full = s.want.resync;
      s.want.resync = s.want.catchUp = false;
      const finished = [...s.finishedRuns];
      s.finishedRuns.clear();
      const out = sink(s);
      try {
        if (full) {
          const first = !s.loaded.value;
          const snapshot = await resync(s.api, s.book, out);
          if (first) {
            s.olderMore.value = snapshot.has_more;
          }
          s.loaded.value = true;
        }
        await catchUp(s.api, s.book, out);
        for (const run of finished) {
          const next = dropRun(s.previews.value, run);
          if (next) {
            s.previews.value = next;
          }
        }
        s.error.value = "";
      } catch (err) {
        if (err === gone) {
          return;
        }
        fail(s, err);
        finished.forEach((r) => s.finishedRuns.add(r));
      }
    }
  } finally {
    s.draining = false;
  }
}

function schedule(s: Internal, full: boolean): Promise<void> {
  if (full) {
    s.want.resync = true;
  } else {
    s.want.catchUp = true;
  }
  if (!s.draining) {
    s.draining = true;
    s.done = drain(s);
  }
  return s.done;
}

/** load runs the first load, or the resync procedure on a loaded store. */
export function load(store: TranscriptStore): Promise<void> {
  const s = store as Internal;
  // Only a first load drains an unloaded store; a second caller joins it.
  return !s.loaded.value && s.draining ? s.done : schedule(s, true);
}

/** idle resolves when the store's current drain (loads and catch-ups) has finished. */
export function idle(store: TranscriptStore): Promise<void> {
  return (store as Internal).done;
}

/** loadEarlier reads one page before the oldest loaded row. */
export function loadEarlier(store: TranscriptStore): Promise<void> {
  const s = store as Internal;
  if (!s.olderMore.value || s.earlier) {
    return s.earlier ?? Promise.resolve();
  }
  s.earlier = (async () => {
    try {
      const page = await s.api.before(s.book.oldest, pageRows);
      const out = sink(s);
      out.check();
      read(s.book, page.rows, page.oldest_id, page.newest_id);
      out.page(page.rows, page.runs);
      s.olderMore.value = page.has_more;
    } catch (err) {
      fail(s, err);
    } finally {
      s.earlier = null;
    }
  })();
  return s.earlier;
}

/** rowOf answers the id of the row that holds message id (a step holds its result too); 0 when none is loaded. */
function rowOf(book: Book, id: number): number {
  for (const item of book.items.values()) {
    if (item.kind === "row" && (item.row.id === id || item.row.step?.result_message_id === id)) {
      return item.row.id;
    }
  }
  return 0;
}

/**
 * loadAround loads message id for a jump to it: after the first load, when it is not loaded but may
 * exist (older than the loaded rows, or inside a gap), one page ending at it and one after it. Unknown
 * ranges between that window and the rows around it become gap rows. It answers the id of the row
 * holding the message, 0 when the conversation has none. Older-page reads are serialised with loadEarlier.
 */
export async function loadAround(store: TranscriptStore, id: number): Promise<number> {
  const s = store as Internal;
  await (s.loaded.value ? s.done : load(s));
  while (s.earlier) {
    await s.earlier;
  }
  const book = s.book;
  const gap = [...book.items.values()].find((i): i is GapItem => i.kind === "gap" && i.after < id && id < i.before);
  if (!current(s) || !s.loaded.value || rowOf(book, id) || (!gap && !(id < book.oldest && s.olderMore.value))) {
    return rowOf(book, id);
  }
  const top = gap ? gap.before : book.oldest;
  s.earlier = (async () => {
    try {
      const below = await s.api.before(id + 1, pageRows);
      const above = await s.api.after(id, pageRows);
      const out = sink(s);
      out.check();
      read(book, below.rows, below.oldest_id, below.newest_id);
      read(book, above.rows, above.oldest_id, above.newest_id);
      if (gap) {
        book.items.delete(gap.key);
        if (below.has_more && below.oldest_id !== undefined && below.oldest_id > gap.after) {
          const rest = gapItem(gap.after, below.oldest_id);
          book.items.set(rest.key, rest);
        }
      } else {
        s.olderMore.value = below.has_more;
      }
      if (above.has_more && above.newest_id !== undefined && above.newest_id < top) {
        const rest = gapItem(above.newest_id, top);
        book.items.set(rest.key, rest);
      }
      mergeRows(book, [...below.rows, ...above.rows]);
      out.page([], [...below.runs, ...above.runs]);
      publish(s);
    } catch (err) {
      fail(s, err);
    } finally {
      s.earlier = null;
    }
  })();
  await s.earlier;
  return rowOf(book, id);
}

/** loadGap pages backwards into a gap; a still unresolved remainder keeps one gap row. */
export async function loadGap(store: TranscriptStore, gap: GapItem): Promise<void> {
  const s = store as Internal;
  try {
    const reached = await backfill(s.api, s.book, sink(s), gap.before, gap.after, true);
    s.book.items.delete(gap.key);
    if (reached.more && reached.oldest > gap.after) {
      const rest = gapItem(gap.after, reached.oldest);
      s.book.items.set(rest.key, rest);
    }
    publish(s);
  } catch (err) {
    fail(s, err);
  }
}

/** trim keeps the newest max items; the dropped ones are re-fetched by "Load earlier". */
export function trim(store: TranscriptStore, max: number): void {
  const s = store as Internal;
  const items = sorted(s.book);
  if (items.length <= max) {
    return;
  }
  items.slice(0, items.length - max).forEach((item) => s.book.items.delete(item.key));
  s.book.oldest = Math.min(...sorted(s.book).filter((i) => i.kind === "row").map((i) => i.order));
  s.olderMore.value = true;
  publish(s);
}

function loadedStores(profileId?: string): Internal[] {
  if (storesGeneration !== generation.value) {
    return [];
  }
  return [...stores.values()].filter((s) => s.loaded.value && (!profileId || s.profileId === profileId));
}

/**
 * transcriptEnvelope applies one stead:update envelope (spec §3.1 event table).
 * Reconnect ("connected") and resync run the resync procedure on every loaded
 * store; conversation events go to the loaded store of that conversation.
 */
export function transcriptEnvelope(envelope: Envelope): void {
  if (envelope.generation !== generation.value) {
    return;
  }
  if (envelope.state === "connected") {
    loadedStores().forEach((s) => void schedule(s, true));
    return;
  }
  const event = envelope.event;
  if (!event) {
    return;
  }
  if (event.kind === "resync") {
    loadedStores(envelope.profile_id).forEach((s) => void schedule(s, true));
    return;
  }
  const s = loadedStores(envelope.profile_id ?? event.profile_id).find((x) => x.conversationId === event.conversation_id);
  if (!s) {
    return;
  }
  switch (event.kind) {
    case "message.appended": {
      if ((event.payload as { id: number }).id > s.book.newest) {
        void schedule(s, false);
      }
      return;
    }
    case "run.started":
    case "run.finished": {
      const p = event.payload as { run_id: string; status?: RunState["status"]; failure?: string; failed_model?: string };
      const next = new Map(s.runs.value);
      next.set(p.run_id, { ...next.get(p.run_id), id: p.run_id, status: p.status ?? "running", failure: p.failure, failed_model: p.failed_model });
      s.runs.value = next;
      if (event.kind === "run.finished") {
        s.finishedRuns.add(p.run_id);
        void schedule(s, false);
      }
      return;
    }
    case "tool.started":
    case "tool.finished": {
      const next = applyTool(s.previews.value, event);
      const p = event.payload as { call_id: string; duration_ms?: number };
      if (next) {
        s.previews.value = next;
      }
      if (p.duration_ms !== undefined) {
        s.durations.value = new Map(s.durations.value).set(p.call_id, p.duration_ms);
      }
      prune(s); // a result committed before the preview arrived removes it again
      return;
    }
    case "snapshot.invalidate": {
      const sections = (event.payload as { sections?: string[] } | undefined)?.sections ?? [];
      if (sections.length === 0 || sections.includes("snapshot")) {
        void schedule(s, false);
      }
      return;
    }
  }
}
