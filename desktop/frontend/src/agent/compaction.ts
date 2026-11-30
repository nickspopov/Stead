// Requested compaction (spec §3.4, API-6d). context.compact only records
// intent; it applies at the next model request. The UI therefore shows
// "Pending" after a request until the context route reports a completed_at
// newer than the request, and never shows success on the receipt alone.

import { signal, type Signal } from "@preact/signals";
import type { CompactionAttempt, ContextState } from "../bridge/capabilities";
import { RequestCompaction } from "../bridge/capabilities";
import type { ApiError } from "../bridge/types";
import { requestID } from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import type { ProfileStore } from "../state/profile";

export interface Requested {
  /** When the request was sent (local clock, same host as the daemon). */
  at: number;
  /** The last attempt as shown when the request was sent. */
  before: string;
}

const requested = new Map<string, Signal<Requested | null>>();
const attempts = new Map<string, string>();

const keyOf = (store: ProfileStore, conversationID: string) => `${store.generation}/${store.profileId}/${conversationID}`;

export function requestedFor(store: ProfileStore, conversationID: string): Signal<Requested | null> {
  const key = keyOf(store, conversationID);
  let s = requested.get(key);
  if (!s) {
    s = signal(null);
    requested.set(key, s);
  }
  return s;
}

/** The confirm form the /compact command opens in the Context tab, keyed like requestedFor. */
export const compactDraft = signal<{ key: string; focus: string } | null>(null);

export function openCompact(store: ProfileStore, conversationID: string, focus: string): void {
  compactDraft.value = { key: keyOf(store, conversationID), focus };
}

export function draftFor(store: ProfileStore, conversationID: string): string | null {
  const d = compactDraft.value;
  return d && d.key === keyOf(store, conversationID) ? d.focus : null;
}

export type CompactionView = { kind: "pending" } | { kind: "attempt"; state: ContextState } | { kind: "none" };

/** compactionView decides what the status line may claim. */
export function compactionView(state: ContextState | null, req: Requested | null): CompactionView {
  const last = state?.last_attempt;
  const done = last?.completed_at ? Date.parse(last.completed_at) : null;
  // A failure has no time; it answers the request only if the attempt changed since.
  const failedSince = !!last && last.status === "failed" && JSON.stringify(last) !== req?.before;
  if (state?.pending || (req && !(done !== null && done > req.at) && !failedSince)) {
    return { kind: "pending" };
  }
  return state?.last_attempt ? { kind: "attempt", state } : { kind: "none" };
}

export type CompactResult = { ok: true } | { unknown: true } | { error: string };

/**
 * requestCompaction sends context.compact. An unknown outcome keeps the
 * request id, so a retry is applied once.
 */
export async function requestCompaction(
  store: ProfileStore,
  conversationID: string,
  focus: string,
  before: CompactionAttempt | null | undefined,
): Promise<CompactResult> {
  const key = keyOf(store, conversationID);
  const sent: Requested = { at: Date.now(), before: JSON.stringify(before ?? null) };
  const rid = attempts.get(key) ?? requestID();
  attempts.set(key, rid);
  try {
    const receipt = await settle(() => RequestCompaction(store.profileId, rid, conversationID, focus));
    if (receipt.status === "pending") {
      return { unknown: true };
    }
    attempts.delete(key);
    if (receipt.status === "rejected") {
      return { error: receipt.detail || "The daemon rejected the compaction request." };
    }
  } catch (err) {
    const error = err as ApiError;
    if (!keepRequestID(error)) {
      attempts.delete(key);
    }
    return { error: error.message };
  }
  requestedFor(store, conversationID).value = sent;
  if (compactDraft.value?.key === key) {
    compactDraft.value = null;
  }
  return { ok: true };
}
