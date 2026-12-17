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

type ByConversation<T> = Map<ProfileStore, Map<string, T>>;

/** keyed returns the value of (store, conversation), creating it; stores no longer current are dropped. */
function keyed<T>(all: ByConversation<T>, store: ProfileStore, conversationID: string, make: () => T): T {
  for (const s of all.keys()) {
    if (!isCurrent(s)) {
      all.delete(s);
    }
  }
  let byConversation = all.get(store);
  if (!byConversation) {
    byConversation = new Map();
    all.set(store, byConversation);
  }
  let value = byConversation.get(conversationID);
  if (value === undefined) {
    value = make();
    byConversation.set(conversationID, value);
  }
  return value;
}

const pending: ByConversation<Signal<ModelSelection | null>> = new Map();
let unsubscribe: (() => void) | null = null;

/** pendingSelection is the accepted selection of the conversation that no run has started with yet. */
export function pendingSelection(store: ProfileStore, conversationID: string): Signal<ModelSelection | null> {
  return keyed(pending, store, conversationID, () => signal(null));
}

/**
 * Outcome is a model change the picker sent that has not been accepted: still
 * sending, of unknown outcome, or failed. It outlives the picker, so closing
 * the picker mid-request neither hides the result nor loses the request id.
 */
export interface Outcome {
  selection: ModelSelection;
  status: "sending" | "unknown" | "failed";
  message: string;
}

const outcomes: ByConversation<Signal<Outcome | null>> = new Map();
const attempts: ByConversation<Attempt> = new Map();

/** outcomeOf is the conversation's unaccepted model change, null when there is none. */
export function outcomeOf(store: ProfileStore, conversationID: string): Signal<Outcome | null> {
  return keyed(outcomes, store, conversationID, () => signal(null));
}

export const unknownOutcome = "Outcome unknown. Press Enter to try again; the same request id will not apply twice.";

/**
 * change sends model.set for the picker under the conversation's attempt
 * (one request id per selection, kept across picker openings) and records the
 * result in outcomeOf. A stale error leaves nothing: its profile is gone.
 */
export async function change(store: ProfileStore, conversationID: string, selection: ModelSelection): Promise<CommitResult> {
  const outcome = outcomeOf(store, conversationID);
  outcome.value = { selection, status: "sending", message: "" };
  const result = await commit(store, conversationID, selection, keyed(attempts, store, conversationID, () => ({ key: "", requestID: "" })));
  if (outcome.value?.selection !== selection) {
    return result; // superseded
  }
  if ("unknown" in result) {
    outcome.value = { selection, status: "unknown", message: unknownOutcome };
  } else if ("error" in result && !bridge.isStale(result.error)) {
    outcome.value = { selection, status: "failed", message: result.error.message };
  } else {
    outcome.value = null;
  }
  return result;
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
  outcomes.clear();
  attempts.clear();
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
