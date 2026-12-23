// Picker state: the daemon-wide model catalog (one load per connection
// generation) and the pending selection per (profile store, conversation).
// A selection the daemon accepted is pending until the conversation's next
// run.started, because model.set applies from the next run.

import { signal, type Signal } from "@preact/signals";
import { generation, onUpdate } from "../bridge/events";
import type { ApiError, CatalogModel, ContextSize, Envelope, ModelSelection } from "../bridge/types";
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

/** SizeChange is a context size the picker sent for a model: on its way, or failed and not yet seen. */
export interface SizeChange {
  size: "standard" | "maximum";
  status: "sending" | "failed";
  message: string;
}

/** Sizes is what the page knows of one profile's context sizes. It outlives the picker, so closing it loses no result. */
interface Sizes {
  /** As last read; null before the first answer. */
  models: Signal<ContextSize[] | null>;
  /** By sizeKey. */
  changes: Signal<Record<string, SizeChange>>;
  /** Counts the starts and ends of changes: a read that overlaps one may hold the state before it. */
  version: number;
}

const sizes = new Map<ProfileStore, Sizes>();
export const sizeKey = (provider: string, model: string) => `${provider}/${model}`;

export function contextSizes(store: ProfileStore): Sizes {
  for (const s of sizes.keys()) {
    if (!isCurrent(s)) {
      sizes.delete(s);
    }
  }
  let value = sizes.get(store);
  if (!value) {
    value = { models: signal(null), changes: signal({}), version: 0 };
    sizes.set(store, value);
  }
  return value;
}

/** readSizes reads until no change overlapped the read; false when the daemon gave no answer. */
async function readSizes(store: ProfileStore, refresh: boolean): Promise<boolean> {
  const known = contextSizes(store);
  for (;;) {
    const version = known.version;
    const result = await bridge.ContextSizes(store.profileId, refresh).catch(() => null);
    if (!result || !isCurrent(store)) {
      return false;
    }
    if (version === known.version) {
      known.models.value = result.models;
      return true;
    }
  }
}

/** loadContextSizes shows the known sizes at once and then the provider's; a failure keeps the last ones. */
export async function loadContextSizes(store: ProfileStore): Promise<void> {
  if (await readSizes(store, false)) {
    await readSizes(store, true);
  }
}

function setChange(known: Sizes, key: string, change: SizeChange | null): void {
  const { [key]: _, ...others } = known.changes.peek();
  known.changes.value = change ? { ...others, [key]: change } : others;
}

/** seenSizeFailure forgets a failure the owner has seen. */
export function seenSizeFailure(store: ProfileStore, key: string): void {
  const known = contextSizes(store);
  if (known.changes.peek()[key]?.status === "failed") {
    setChange(known, key, null);
  }
}

/**
 * chooseContextSize sets a model's size for the whole agent, one change of a
 * model at a time. After an error it reads the sizes: when they have the new
 * size only the answer was lost, otherwise the change is shown as failed.
 */
export async function chooseContextSize(store: ProfileStore, provider: string, model: string, size: "standard" | "maximum"): Promise<void> {
  const known = contextSizes(store);
  const key = sizeKey(provider, model);
  if (known.changes.peek()[key]?.status === "sending") {
    return;
  }
  const own = (list: ContextSize[] | null) => list?.find((s) => sizeKey(s.provider, s.model) === key);
  setChange(known, key, { size, status: "sending", message: "" });
  known.version++;
  let message = "";
  try {
    const answer = own((await bridge.SetContextSize(store.profileId, provider, model, size)).models);
    // The answer may be older than another model's change, so only this model is taken from it.
    known.models.value = known.models.peek()?.map((s) => (answer && sizeKey(s.provider, s.model) === key ? answer : s)) ?? null;
  } catch (err) {
    message = (err as ApiError).message || "The context size was not changed.";
  }
  known.version++;
  if (!isCurrent(store)) {
    return;
  }
  if (message) {
    if (await readSizes(store, false)) {
      const now = own(known.models.peek());
      if (now && now.current === (size === "maximum" ? now.maximum : now.standard)) {
        message = "";
      }
    } else {
      message = `It is not known whether the size changed: ${message}`;
    }
  }
  setChange(known, key, message ? { size, status: "failed", message } : null);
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
  /** The request id a retry of this same selection reuses; absent when the daemon settled it. */
  requestID?: string;
}

const outcomes: ByConversation<Signal<Outcome | null>> = new Map();
/** Per conversation: changes sent and the newest one accepted, so a late acceptance never overrides a newer one. */
const sequence: ByConversation<{ sent: number; accepted: number }> = new Map();

/** outcomeOf is the conversation's unaccepted model change, null when there is none. */
export function outcomeOf(store: ProfileStore, conversationID: string): Signal<Outcome | null> {
  return keyed(outcomes, store, conversationID, () => signal(null));
}

export const unknownOutcome = "Outcome unknown. Press Enter to try again; the same request id will not apply twice.";

/**
 * change sends model.set for one conversation and records the result in
 * outcomeOf; every model change of a conversation goes through it.
 *
 * Request ids: a change reuses a request id only to retry the same selection
 * whose outcome is still unresolved (unknown, or a failure that kept its id).
 * Any newer change replaces that outcome, so a spent or abandoned id is never
 * sent for a later change: the daemon answers a known id with its old receipt
 * without applying anything.
 *
 * Ordering: only the newest change sent owns the outcome; an older one that
 * settles later neither shows its result nor replaces the pending selection of
 * a newer accepted change. A stale error leaves nothing: its profile is gone.
 */
export async function change(store: ProfileStore, conversationID: string, selection: ModelSelection): Promise<CommitResult> {
  const outcome = outcomeOf(store, conversationID);
  const order = keyed(sequence, store, conversationID, () => ({ sent: 0, accepted: 0 }));
  const prior = outcome.peek();
  const key = keyOf(selection);
  const retry = prior && prior.status !== "sending" && prior.requestID && keyOf(prior.selection) === key;
  const attempt: Attempt = retry ? { key, requestID: prior.requestID! } : { key: "", requestID: "" };
  const seq = ++order.sent;
  outcome.value = { selection, status: "sending", message: "" };
  const result = await commit(store, conversationID, selection, attempt, () => {
    if (seq < order.accepted) {
      return false;
    }
    order.accepted = seq;
    return true;
  });
  if (seq !== order.sent || outcome.peek()?.status !== "sending") {
    return result; // a newer change owns the outcome
  }
  const requestID = attempt.key ? attempt.requestID : undefined;
  if ("unknown" in result) {
    outcome.value = { selection, status: "unknown", message: unknownOutcome, requestID };
  } else if ("error" in result && !bridge.isStale(result.error)) {
    outcome.value = { selection, status: "failed", message: result.error.message, requestID };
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
  sizes.clear();
  pending.clear();
  outcomes.clear();
  sequence.clear();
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
 * pending selection, and only when accept (if given) agrees; an error or an
 * unknown outcome leaves the previous one.
 */
export async function commit(store: ProfileStore, conversationID: string, selection: ModelSelection, attempt: Attempt, accept: () => boolean = () => true): Promise<CommitResult> {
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
  if (isCurrent(store) && accept()) {
    watch();
    pendingSelection(store, conversationID).value = selection;
  }
  return { ok: true };
}
