// Requested compaction (spec §3.4, API-6d). context.compact records the
// request and the daemon starts it at once, or when the active run ends. The
// UI shows "Compacting" after a request until the context route reports the
// request resolved (finished_at, completed or failed) after it was first sent,
// and never shows success on the receipt alone.

import { signal, type Signal } from "@preact/signals";
import type { ContextState } from "../bridge/capabilities";
import { RequestCompaction } from "../bridge/capabilities";
import type { ApiError } from "../bridge/types";
import { requestID } from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import type { ProfileStore } from "../state/profile";

export interface Requested {
  /** When the request was sent (local clock, same host as the daemon). */
  at: number;
}

const requested = new Map<string, Signal<Requested | null>>();
/** A request whose outcome is unknown; a retry resends it unchanged and keeps its time. */
const attempts = new Map<string, { rid: string; focus: string; at: number }>();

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

export type CompactionView = { kind: "pending" } | { kind: "attempt"; state: ContextState } | { kind: "failed" } | { kind: "none" };

/** compactionView decides what the status line may claim. */
export function compactionView(state: ContextState | null, req: Requested | null): CompactionView {
  const finished = state?.finished_at;
  if (state?.pending || (req && !(finished && Date.parse(finished) >= req.at))) {
    return { kind: "pending" };
  }
  // A request can fail before the context records an attempt; the attempt shown is then older.
  const attempted = state?.last_attempt?.finished_at;
  if (req && state?.status === "failed" && !(attempted && Date.parse(attempted) >= req.at)) {
    return { kind: "failed" };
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
): Promise<CompactResult> {
  const key = keyOf(store, conversationID);
  const attempt = attempts.get(key) ?? { rid: requestID(), focus, at: Date.now() };
  attempts.set(key, attempt);
  try {
    const receipt = await settle(() => RequestCompaction(store.profileId, attempt.rid, conversationID, attempt.focus));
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
  requestedFor(store, conversationID).value = { at: attempt.at };
  return { ok: true };
}

export function resultNote(result: CompactResult): string {
  if ("ok" in result) {
    return "Compacting context…";
  }
  return "unknown" in result ? "Outcome unknown. Request again — the same request id will not run twice." : result.error;
}
