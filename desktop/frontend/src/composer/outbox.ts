// Sent owner messages waiting for their transcript row. The transcript shows
// them as pending bubbles at its tail (transcript/pending.tsx); a message is
// confirmed, and its bubble gone, when an owner row with the same text arrives
// after the newest row known at send time. Daemon queue items (work/state.ts)
// are shown in the same style, merged with the local message of the same work id.

import { signal } from "@preact/signals";
import type { InputMode } from "../bridge/types";
import type { Item } from "../transcript/completeness";
import type { QueueItem } from "../work/api";

export interface Sent {
  readonly requestID: string;
  readonly text: string;
  readonly mode: InputMode;
  readonly attachments: readonly string[];
  /** Newest message id at send time; only later owner rows confirm it. Infinity: no row confirms it. */
  readonly after: number;
  readonly state: "sending" | "accepted" | "unknown" | "failed";
  readonly workID?: string;
  readonly error?: string;
  /** The admitted work was seen queued or running, or had finished; neither queued nor running now, with no row, it is gone (cancelled or already in history). */
  readonly seen?: boolean;
  /** The work was seen in the queue; leaving it with no row means it was cancelled, even while a run is active. */
  readonly queued?: boolean;
}

export interface Bubble {
  readonly key: string;
  readonly text: string;
  readonly mode: string;
  readonly state: "sending" | "queued" | "unknown" | "failed";
  readonly error?: string;
  readonly sent?: Sent;
  readonly item?: QueueItem;
}

/** Actions the composer binds for its conversation: they need its receipts state and submit function. */
export interface Actions {
  /** The message is the composer's unresolved request, so Check status and Send again apply. */
  resolvable(sent: Sent): boolean;
  check(sent: Sent): void;
  retry(sent: Sent): void;
  dismiss(sent: Sent): void;
  edit(sent: Sent): void;
}

export const outbox = signal<Readonly<Record<string, readonly Sent[]>>>({});
/** Row ids that already confirmed a message, per outbox key: a row confirms at most one message, ever. */
export const claimed = new Map<string, Set<number>>();
export const actions = new Map<string, Actions>();

export const outboxKey = (profileId: string, conversationId: string) => `${profileId}/${conversationId}`;

export function sentFor(key: string): readonly Sent[] {
  return outbox.value[key] ?? [];
}

export function put(key: string, list: readonly Sent[]): void {
  const next = { ...outbox.value };
  if (list.length) {
    next[key] = list;
  } else {
    delete next[key];
  }
  outbox.value = next;
}

/** upsert adds a message or replaces the one with the same request id, keeping its place. */
export function upsert(key: string, sent: Sent): void {
  const list = sentFor(key);
  const i = list.findIndex((s) => s.requestID === sent.requestID);
  put(key, i < 0 ? [...list, sent] : list.map((s, j) => (j === i ? sent : s)));
}

export function drop(key: string, requestID: string): void {
  put(key, sentFor(key).filter((s) => s.requestID !== requestID));
}

function matches(row: Item, s: Sent): boolean {
  if (row.kind !== "row" || row.row.kind !== "user" || row.row.source?.kind !== "owner" || row.row.id <= s.after) {
    return false;
  }
  const text = row.row.text?.text ?? "";
  return row.row.text?.truncated ? s.text.startsWith(text) : text.trim() === s.text.trim();
}

/**
 * reconcile returns the messages still pending and the rows that confirmed
 * messages: an owner row not in `taken` confirms at most one message, in send
 * order; admitted work that left the queue, or was queued or running and is
 * neither now, with no row, was cancelled. A message newly queued or running is marked.
 */
export function reconcile(
  list: readonly Sent[],
  items: readonly Item[],
  queue: readonly QueueItem[],
  running: boolean,
  taken: ReadonlySet<number> = new Set(),
): { pending: readonly Sent[]; rows: number[] } {
  const rows: number[] = [];
  const queued = new Set(queue.map((q) => q.work_id));
  const out: Sent[] = [];
  for (const s of list) {
    if (s.state !== "failed") {
      const row = items.find((i) => i.kind === "row" && !taken.has(i.row.id) && !rows.includes(i.row.id) && matches(i, s));
      if (row?.kind === "row") {
        rows.push(row.row.id);
        continue;
      }
    }
    if (s.state !== "accepted") {
      out.push(s);
      continue;
    }
    const inQueue = !!s.workID && queued.has(s.workID);
    const live = running || inQueue;
    if ((s.queued && !inQueue) || (s.seen && !live)) {
      continue;
    }
    out.push(live && (!s.seen || (inQueue && !s.queued)) ? { ...s, seen: true, ...(inQueue && { queued: true }) } : s);
  }
  return { pending: out.length === list.length && out.every((s, i) => s === list[i]) ? list : out, rows };
}

/** bubbles orders the pending view: the daemon queue in its order, then the local messages not in it, in send order. */
export function bubbles(list: readonly Sent[], queue: readonly QueueItem[]): Bubble[] {
  const byWork = new Map(list.filter((s) => s.workID).map((s) => [s.workID!, s]));
  const queued = new Set(queue.map((q) => q.work_id));
  const local = (s: Sent): Bubble => ({
    key: s.requestID,
    text: s.text,
    mode: s.mode,
    state: s.state === "accepted" ? "sending" : s.state,
    error: s.error,
    sent: s,
  });
  const fromQueue = queue.map((q): Bubble => {
    const s = byWork.get(q.work_id);
    return { key: s?.requestID ?? q.work_id, text: s?.text ?? q.preview.text, mode: q.mode, state: "queued", sent: s, item: q };
  });
  return [...fromQueue, ...list.filter((s) => !s.workID || !queued.has(s.workID)).map(local)];
}
