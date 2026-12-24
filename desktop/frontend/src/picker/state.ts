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

/**
 * SizeChange is a context size the picker sent for a model: on its way, of
 * unknown result until the sizes can be read, or failed and not yet seen.
 */
export interface SizeChange {
  size: "standard" | "maximum";
  status: "sending" | "unknown" | "failed";
  message: string;
}

/**
 * Sizes is what the page knows of one profile's context sizes. It outlives the
 * picker, so closing it loses no result. No request waits for another one:
 * reads are numbered by their start, and one that started before the read shown
 * last, or before a change ended, is dropped.
 */
interface Sizes {
  /** As last read; null while they are not known. */
  models: Signal<ContextSize[] | null>;
  /** By sizeKey. */
  changes: Signal<Record<string, SizeChange>>;
  /** The number of the last read or end of a change. */
  last: number;
  /** Reads with a lower number are too old to show. */
  oldest: number;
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
    value = { models: signal(null), changes: signal({}), last: 0, oldest: 0 };
    sizes.set(store, value);
  }
  return value;
}

function setChange(known: Sizes, key: string, change: SizeChange | null): void {
  const { [key]: _, ...others } = known.changes.peek();
  known.changes.value = change ? { ...others, [key]: change } : others;
}

/** publish shows sizes just read and settles the changes whose result was unknown. */
function publish(known: Sizes, models: ContextSize[]): void {
  known.models.value = models;
  for (const [key, change] of Object.entries(known.changes.peek())) {
    if (change.status === "unknown") {
      const now = models.find((s) => sizeKey(s.provider, s.model) === key);
      const done = now && now.current === (change.size === "maximum" ? now.maximum : now.standard);
      setChange(known, key, done ? null : { ...change, status: "failed" });
    }
  }
}

/** answerMs bounds the wait for an answer the daemon has at once. */
export const answerMs = 15_000;

/** answered is the request's result, or an error when there is none in time; a later one is ignored. */
export function answered<T>(request: Promise<T>, ms = answerMs): Promise<T> {
  let timer: ReturnType<typeof setTimeout>;
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject({ code: "unavailable", message: "Stead did not answer in time.", retryable: true }), ms);
  });
  return Promise.race([request, late]).finally(() => clearTimeout(timer));
}

/** readSizes shows the sizes the daemon knows now, unless something newer is shown; false when it did not answer. */
async function readSizes(store: ProfileStore, known: Sizes): Promise<boolean> {
  if (!isCurrent(store)) {
    return false;
  }
  const number = ++known.last;
  const result = await answered(bridge.ContextSizes(store.profileId, false)).catch(() => null);
  if (!result || !isCurrent(store)) {
    return false;
  }
  if (number >= known.oldest) {
    known.oldest = number;
    publish(known, result.models);
  }
  return true;
}

/**
 * loadContextSizes shows the known sizes at once and reads them again when the
 * daemon has asked the provider, which can take seconds. A failure keeps what
 * is shown.
 */
export async function loadContextSizes(store: ProfileStore): Promise<void> {
  const known = contextSizes(store);
  await readSizes(store, known);
  if (isCurrent(store) && (await bridge.ContextSizes(store.profileId, true).catch(() => null))) {
    await readSizes(store, known);
  }
}

/** seenSizeFailure forgets a failure the owner has seen; an unknown result stays until it is known. */
export function seenSizeFailure(store: ProfileStore, key: string): void {
  const known = contextSizes(store);
  if (known.changes.peek()[key]?.status === "failed") {
    setChange(known, key, null);
  }
}

/**
 * chooseContextSize sets a model's size for the whole agent, one change of a
 * model at a time. It sends at once, so to the home on screen. Then the sizes
 * are read: only a read started after the change shows its result, and after an
 * error it tells whether only the answer was lost. Until one succeeds no size is
 * shown as chosen.
 */
export async function chooseContextSize(store: ProfileStore, provider: string, model: string, size: "standard" | "maximum"): Promise<void> {
  const known = contextSizes(store);
  const key = sizeKey(provider, model);
  if (!isCurrent(store) || known.changes.peek()[key]?.status === "sending") {
    return;
  }
  setChange(known, key, { size, status: "sending", message: "" });
  let unknown: SizeChange | null = null;
  try {
    // The sizes in the answer are not used: reads may have shown newer ones since.
    await answered(bridge.SetContextSize(store.profileId, provider, model, size));
  } catch (err) {
    unknown = { size, status: "unknown", message: (err as ApiError).message || "The context size was not changed." };
  }
  const end = ++known.last;
  known.oldest = end;
  if (unknown) {
    known.models.value = null;
    setChange(known, key, unknown);
  }
  const read = await readSizes(store, known);
  if (!read && known.oldest === end) {
    known.models.value = null; // nothing newer than the change was read
  }
  if (!unknown) {
    setChange(known, key, null);
  }
}

export type ByConversation<T> = Map<ProfileStore, Map<string, T>>;

/** keyed returns the value of (store, conversation), creating it; stores no longer current are dropped. */
export function keyed<T>(all: ByConversation<T>, store: ProfileStore, conversationID: string, make: () => T): T {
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
