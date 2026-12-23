// Transcript completeness (spec §3.1). Rows from snapshot, history?before=
// and history?after= pages merge into one keyed book: a step is keyed by its
// call_id, so a call row and an orphan result row coalesce; every other row is
// keyed by its message id. Items are ordered by the smallest message id they
// contain. No procedure assumes that one page is complete on its own.

import type { ChatQuote, HistoryPage, Row, RunState, Snapshot, Step } from "../bridge/types";

// API-4 row metadata (internal/localapi/types.go Row, Source, Snapshot.Runs,
// HistoryPage.OldestID/NewestID/Runs). Absent on rows stored before provenance columns existed.
export interface Source {
  kind: string;
  via?: string;
  id?: string;
  name?: string;
  relation?: string;
  event?: string;
  job_kind?: string;
  status?: string;
  update?: boolean;
  /** The admitting work (QueueItem.work_id) of a row from the work queue. */
  work_id?: string;
  /** The input.submit request (Receipt.request_id) of local owner input. */
  request_id?: string;
  origin_request_id?: string;
  /** Owner input: the key of the agent message it replies to. */
  reply_to?: string;
  /** Owner input that set the goal of the conversation. */
  goal?: boolean;
}

export interface TranscriptRow extends Row {
  source?: Source;
  created_at?: string;
  run_id?: string;
  /** Owner rows of an ordinary conversation that reply to an agent message: its quote (author agent). */
  quote?: ChatQuote;
}

export interface TranscriptSnapshot extends Snapshot {
  rows: TranscriptRow[];
  runs: RunState[];
}

export interface TranscriptPage extends HistoryPage {
  rows: TranscriptRow[];
  /** Lowest and highest message id the page read, rows or not; absent when it read nothing. */
  oldest_id?: number;
  newest_id?: number;
  runs: RunState[];
}

/** The reads the procedures need, bound to one profile and conversation. */
export interface TranscriptAPI {
  snapshot(limit: number): Promise<TranscriptSnapshot>;
  before(messageID: number, limit: number): Promise<TranscriptPage>;
  after(messageID: number, limit: number): Promise<TranscriptPage>;
}

export type RowItem = { kind: "row"; key: string; order: number; row: TranscriptRow };
/** Messages with ids in (after, before) are unknown: "⋯ History gap — load". */
export type GapItem = { kind: "gap"; key: string; order: number; after: number; before: number };
export type Item = RowItem | GapItem;

export interface Book {
  items: Map<string, Item>;
  /** Highest message id read so far: the next after= cursor. 0 when nothing was read. */
  newest: number;
  /** Lowest message id read so far: the next before= cursor. 0 when nothing was read. */
  oldest: number;
}

export const pageRows = 50; // MaxPageRows, internal/localapi/apiserver/server.go
export const overlapPages = 10;

export const emptyBook = (): Book => ({ items: new Map(), newest: 0, oldest: 0 });

export function keyOf(row: Row): string {
  return row.kind === "step" && row.step ? "s:" + row.step.call_id : "m:" + row.id;
}

function mergeStep(a: TranscriptRow, b: TranscriptRow): TranscriptRow {
  const [call, other] = a.id <= b.id ? [a, b] : [b, a]; // the call row has the smaller id
  const c = call.step as Step;
  const o = other.step as Step;
  const result = o.result_message_id ? o : c;
  return { ...call, step: { ...result, call_id: c.call_id, tool_name: c.tool_name || o.tool_name, code: c.code.bytes ? c.code : o.code, duration_ms: result.duration_ms ?? c.duration_ms ?? o.duration_ms } };
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/** mergeRows adds rows to book and answers whether an item changed. Unchanged items keep their object. */
export function mergeRows(book: Book, rows: TranscriptRow[]): boolean {
  let changed = false;
  for (const row of rows) {
    const key = keyOf(row);
    const old = book.items.get(key);
    const next = old?.kind === "row" && row.kind === "step" ? mergeStep(old.row, row) : row;
    if (old?.kind === "row" && same(old.row, next)) {
      continue;
    }
    book.items.set(key, { kind: "row", key, order: next.id, row: next });
    changed = true;
  }
  return changed;
}

/** read moves the book's cursors over the ids a page read. */
export function read(book: Book, rows: Row[], oldest?: number, newest?: number): void {
  const ids = rows.flatMap((r) => [r.id, r.step?.result_message_id ?? r.id]);
  const lo = oldest ?? Math.min(...ids);
  const hi = newest ?? Math.max(...ids);
  if (Number.isFinite(lo)) {
    book.oldest = book.oldest === 0 ? lo : Math.min(book.oldest, lo);
  }
  if (Number.isFinite(hi)) {
    book.newest = Math.max(book.newest, hi);
  }
}

export function sorted(book: Book): Item[] {
  return [...book.items.values()].sort((a, b) => a.order - b.order);
}

export function gapItem(after: number, before: number): GapItem {
  return { kind: "gap", key: "gap:" + before, order: before - 0.5, after, before };
}

export interface Sink {
  /** merges one page's rows and runs into the store. */
  page(rows: TranscriptRow[], runs: RunState[]): void;
  /** throws when the store the procedure writes to is gone. */
  check(): void;
}

/** catchUp reads history?after=<newest read id> until has_more is false. */
export async function catchUp(api: TranscriptAPI, book: Book, sink: Sink): Promise<void> {
  for (let more = true; more; ) {
    const page = await api.after(book.newest, pageRows);
    sink.check();
    read(book, page.rows, page.oldest_id, page.newest_id);
    sink.page(page.rows, page.runs);
    more = page.has_more;
  }
}

/**
 * backfill pages backwards from oldest until it reads an id at or below
 * known, or history ends, within overlapPages pages. It answers the lowest id
 * reached and whether older messages remain.
 */
export async function backfill(api: TranscriptAPI, book: Book, sink: Sink, oldest: number, known: number, more: boolean) {
  for (let pages = 0; more && oldest > known && pages < overlapPages; pages++) {
    const page = await api.before(oldest, pageRows);
    sink.check();
    read(book, page.rows, page.oldest_id, page.newest_id);
    sink.page(page.rows, page.runs);
    oldest = page.oldest_id ?? oldest;
    more = page.has_more && page.oldest_id !== undefined;
  }
  return { oldest, more };
}

/**
 * resync is the first load and the reconnect procedure: the snapshot, then
 * pages backwards until they overlap the newest id read before; when they do
 * not within overlapPages, one gap row marks the unknown range.
 */
export async function resync(api: TranscriptAPI, book: Book, sink: Sink & { gap(item: GapItem): void }): Promise<TranscriptSnapshot> {
  const known = book.newest;
  const snapshot = await api.snapshot(pageRows);
  sink.check();
  const first = Math.min(...snapshot.rows.map((r) => r.id));
  read(book, snapshot.rows);
  sink.page(snapshot.rows, snapshot.runs);
  if (known === 0 || !Number.isFinite(first)) {
    return snapshot;
  }
  const reached = await backfill(api, book, sink, first, known, snapshot.has_more);
  if (reached.more && reached.oldest > known) {
    sink.gap(gapItem(known, reached.oldest));
  }
  return snapshot;
}
