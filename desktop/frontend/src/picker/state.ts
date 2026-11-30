// Picker state: the daemon-wide model catalog (one load per connection
// generation) and the pending selection per (profile store, conversation).
// A selection the daemon accepted is pending until the conversation's next
// run.started, because model.set applies from the next run.

import { signal, type Signal } from "@preact/signals";
import { generation, onUpdate } from "../bridge/events";
import type { ApiError, CatalogModel, Envelope, ModelSelection } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { isCurrent, targets, type ProfileStore } from "../state/profile";

/** The open picker's starting query, null while closed (one composer shows at a time). */
export const pickerQuery = signal<string | null>(null);

let catalog: { generation: number; models: Promise<CatalogModel[]> } | null = null;

/** loadCatalog reads GET /v1/models once per generation; a failed load is retried on the next call. */
export function loadCatalog(): Promise<CatalogModel[]> {
  if (!catalog || catalog.generation !== generation.value) {
    const models = bridge.Models().then((c) => c.models);
    const entry = { generation: generation.value, models };
    catalog = entry;
    models.catch(() => {
      if (catalog === entry) {
        catalog = null;
      }
    });
  }
  return catalog.models;
}

const pending = new Map<ProfileStore, Map<string, Signal<ModelSelection | null>>>();
let unsubscribe: (() => void) | null = null;

/** pendingSelection is the accepted selection of the conversation that no run has started with yet. */
export function pendingSelection(store: ProfileStore, conversationID: string): Signal<ModelSelection | null> {
  for (const s of pending.keys()) {
    if (!isCurrent(s)) {
      pending.delete(s);
    }
  }
  let byConversation = pending.get(store);
  if (!byConversation) {
    byConversation = new Map();
    pending.set(store, byConversation);
  }
  let selection = byConversation.get(conversationID);
  if (!selection) {
    selection = signal(null);
    byConversation.set(conversationID, selection);
  }
  return selection;
}

/** observe clears the pending selection of the conversation a run.started envelope names. */
export function observe(envelope: Envelope): void {
  const event = envelope.event;
  if (event?.kind !== "run.started" || !event.conversation_id) {
    return;
  }
  for (const [store, byConversation] of pending) {
    if (targets(store, envelope)) {
      const selection = byConversation.get(event.conversation_id);
      if (selection) {
        selection.value = null;
      }
    }
  }
}

function watch() {
  unsubscribe ??= onUpdate(observe);
}

/** resetPicker drops the catalog, pending selections and the event subscription (tests). */
export function resetPicker(): void {
  catalog = null;
  pending.clear();
  unsubscribe?.();
  unsubscribe = null;
}

export type CommitResult = { ok: true } | { unknown: true } | { error: ApiError };

/**
 * Attempt keeps one request id per selection: a retry of the same selection
 * after an unknown outcome reuses it, so the daemon applies it once.
 */
export interface Attempt {
  key: string;
  requestID: string;
}

const keyOf = (s: ModelSelection) => `${s.provider}/${s.model}/${s.thinking ?? ""}`;

/**
 * commit sends model.set. Only an accepted or settled receipt becomes the
 * pending selection; an error or an unknown outcome leaves the previous one.
 */
export async function commit(store: ProfileStore, conversationID: string, selection: ModelSelection, attempt: Attempt): Promise<CommitResult> {
  const key = keyOf(selection);
  if (attempt.key !== key) {
    attempt.key = key;
    attempt.requestID = bridge.requestID();
  }
  const requestID = attempt.requestID;
  try {
    const receipt = await settle(() =>
      bridge.SetModel(store.profileId, requestID, conversationID, selection.provider, selection.model, selection.thinking ?? ""),
    );
    if (receipt.status === "pending") {
      return { unknown: true };
    }
    if (receipt.status === "rejected") {
      attempt.key = "";
      return { error: { code: "rejected", message: receipt.detail || "The daemon rejected the model change.", retryable: false } };
    }
  } catch (err) {
    const error = err as ApiError;
    if (!keepRequestID(error)) {
      attempt.key = "";
    }
    return { error };
  }
  if (isCurrent(store)) {
    watch();
    pendingSelection(store, conversationID).value = selection;
  }
  return { ok: true };
}
