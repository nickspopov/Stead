// Sent owner messages waiting for their transcript row. The transcript shows
// them as pending bubbles at its tail (transcript/pending.tsx). A history row
// carries the ids that admitted it (Source.request_id, Source.work_id): a
// message is confirmed, and its bubble gone, when a row with its request id or
// work id is in the transcript. Owner messages in the daemon queue
// (work/state.ts), also from another device, are shown in the same style, merged
// with the local message of the same work id, until a row with their work id is
// in the transcript; the queue snapshot may lag. Other queued work is not shown.

import { signal } from "@preact/signals";
import type { InputMode } from "../bridge/types";
import type { Item } from "../transcript/completeness";
import type { QueueItem } from "../work/api";
import type { GoalInput } from "./receipts";
import type { ReplyTo } from "./reply";

export interface Sent {
  readonly requestID: string;
  readonly text: string;
  readonly mode: InputMode;
  readonly attachments: readonly string[];
  readonly epoch?: number;
  readonly replyTo?: ReplyTo;
  /** The message sets the goal of the conversation. */
  readonly goal?: GoalInput;
  readonly state: "sending" | "accepted" | "unknown" | "failed";
  readonly workID?: string;
  readonly error?: string;
  /** It was admitted before this page asked, so its row may be older than the rows the page has read. */
  readonly past?: boolean;
  /** The work of a past message runs: the message is not shown while older rows are not read (transcript/pending.tsx). */
  readonly begun?: boolean;
  /** The work was seen in the daemon queue. */
  readonly queued?: boolean;
  /** The admitted work is neither queued nor in history, and its status was asked for (Actions.verify) in this state: `queued|running`. */
  readonly verified?: string;
}

export interface Bubble {
  readonly key: string;
  readonly text: string;
  readonly mode: string;
  readonly state: "sending" | "queued" | "unknown" | "failed";
  readonly error?: string;
  readonly replyTo?: ReplyTo;
  readonly goal?: boolean;
  readonly sent?: Sent;
  readonly item?: QueueItem;
}

/** Actions the composer binds for its conversation: they need its receipts state and submit function. */
export interface Actions {
  /** The goal was refused and is the saved draft again; goal names the one that stands in its way, "" for none. */
  refused(sent: Sent, goal: string, error: string): void;
  check(sent: Sent): void;
  retry(sent: Sent): void;
  dismiss(sent: Sent): void;
  edit(sent: Sent): void;
  /** The message's row is in history: its record goes and it is never posted again. */
  confirmed(sent: Sent): void;
  /** Asks the daemon for the work status; the message is dropped only when its work is settled (`settled`). */
  verify(sent: Sent): void;
}

/** settled tells whether a work status is final: the work will never write a history row it has not written already. */
export const settled = (status: string | undefined) => !!status && ["completed", "failed", "interrupted", "cancelled", "deleted"].includes(status);

export const outbox = signal<Readonly<Record<string, readonly Sent[]>>>({});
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

/** Admitted ids of the history rows: the work ids and local request ids already in the transcript. */
export interface InHistory {
  readonly works: ReadonlySet<string>;
  readonly requests: ReadonlySet<string>;
}

export function inHistory(items: readonly Item[]): InHistory {
  const works = new Set<string>();
  const requests = new Set<string>();
  for (const i of items) {
    const source = i.kind === "row" ? i.row.source : undefined;
    if (source?.work_id) {
      works.add(source.work_id);
    }
    if (source?.request_id) {
      requests.add(source.request_id);
    }
  }
  return { works, requests };
}

/**
 * reconcile returns the messages still pending, those confirmed by a history
 * row with their request or work id, and those whose admitted work is neither
 * queued nor in history in a state (was queued, run active) not yet verified.
 * Leaving the queue is no proof of cancellation: the work may have started and
 * its row not arrived yet, so such a message is verified, never dropped here.
 */
export function reconcile(
  list: readonly Sent[],
  history: InHistory,
  queue: readonly QueueItem[],
  running: boolean,
): { pending: readonly Sent[]; confirmed: Sent[]; verify: Sent[] } {
  const queued = new Set(queue.map((q) => q.work_id));
  const out: Sent[] = [];
  const confirmed: Sent[] = [];
  const verify: Sent[] = [];
  for (const s of list) {
    if (history.requests.has(s.requestID) || (s.workID && history.works.has(s.workID))) {
      confirmed.push(s);
      continue;
    }
    if (s.state !== "accepted" || !s.workID) {
      out.push(s);
      continue;
    }
    if (queued.has(s.workID)) {
      out.push(s.queued ? s : { ...s, queued: true });
      continue;
    }
    const state = `${!!s.queued}|${running}`;
    if (s.verified === state) {
      out.push(s);
      continue;
    }
    const next = { ...s, verified: state };
    verify.push(next);
    out.push(next);
  }
  return { pending: out.length === list.length && out.every((s, i) => s === list[i]) ? list : out, confirmed, verify };
}

/**
 * bubbles orders the pending view: the owner messages of the daemon queue in its
 * order, without work already in history, then the local messages not in it, in send order.
 */
export function bubbles(list: readonly Sent[], queue: readonly QueueItem[], history: InHistory): Bubble[] {
  const byWork = new Map(list.filter((s) => s.workID).map((s) => [s.workID!, s]));
  const waiting = queue.filter((q) => (q.owner || byWork.has(q.work_id)) && !history.works.has(q.work_id));
  const queued = new Set(waiting.map((q) => q.work_id));
  const local = (s: Sent): Bubble => ({
    key: s.requestID,
    text: s.text,
    mode: s.mode,
    state: s.state === "accepted" ? "sending" : s.state,
    error: s.error,
    replyTo: s.replyTo,
    goal: !!s.goal,
    sent: s,
  });
  const fromQueue = waiting.map((q): Bubble => {
    const s = byWork.get(q.work_id);
    return { key: s?.requestID ?? q.work_id, text: s?.text ?? q.preview.text, mode: q.mode, state: "queued", replyTo: s?.replyTo, goal: !!s?.goal || !!q.goal, sent: s, item: q };
  });
  return [...fromQueue, ...list.filter((s) => !s.workID || !queued.has(s.workID)).map(local)];
}
