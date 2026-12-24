// The claude CLI's own tools: which ones a conversation has, and which ones the
// CLI and the owner's Claude account offer. As with the context sizes, only
// reads are shown: they are numbered by their start, and one that started
// before the read shown last, or before a change ended, is dropped.

import { signal, type Signal } from "@preact/signals";
import { onUpdate } from "../bridge/events";
import type { ApiError, NativeTool, Receipt } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { settle } from "../composer/receipts";
import { isCurrent, targets, type ProfileStore } from "../state/profile";
import { answered, keyed, type ByConversation } from "./state";

/** Only conversations on this provider have native tools. */
export const nativeProvider = "claude-cli";
export const connectorPrefix = "claude.ai ";

/** ToolChange is one tool turned on or off that is not confirmed yet. */
export interface ToolChange {
  name: string;
  on: boolean;
  status: "sending" | "unknown" | "failed";
  message: string;
  requestID: string;
}

interface Known {
  /** As last read, null before the first read; error says why a newer one is missing. */
  tools: Signal<string[] | null>;
  error: Signal<string>;
  change: Signal<ToolChange | null>;
  /** The run in progress still has the tools from before a change. */
  pending: Signal<boolean>;
  /** The number of the last read or end of a change. */
  last: number;
  /** Reads with a lower number are too old to show. */
  oldest: number;
}

const conversations: ByConversation<Known> = new Map();

export function toolsOf(store: ProfileStore, id: string): Known {
  return keyed(conversations, store, id, () => ({ tools: signal(null), error: signal(""), change: signal(null), pending: signal(false), last: 0, oldest: 0 }));
}

/** readTools shows the list that the next run has now. */
export async function readTools(store: ProfileStore, id: string): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = toolsOf(store, id);
  const number = ++known.last;
  let tools: string[] | null = null;
  let error = "";
  try {
    const { model, native_tools } = (await answered(bridge.Snapshot(store.profileId, id, 1))).conversation;
    // Without the provider the daemon could not read the settings, and a missing list does not mean an empty one.
    if (model.provider === nativeProvider) {
      tools = native_tools ?? [];
    } else {
      error = model.provider ? "The conversation is on another model now." : "Stead could not read its settings.";
    }
  } catch (err) {
    error = (err as ApiError).message || "Stead did not answer.";
  }
  if (!isCurrent(store) || number < known.oldest || (!tools && number < known.last)) {
    return; // a failure says nothing when a newer read is on its way
  }
  known.oldest = number;
  known.error.value = error;
  if (!tools) {
    return;
  }
  known.tools.value = tools;
  const change = known.change.peek();
  if (change?.status === "unknown" && tools.includes(change.name) === change.on) {
    known.change.value = null; // only its answer was lost
  }
}

/** watchTools reads the list now and whenever it may have changed, on this or another device. */
export function watchTools(store: ProfileStore, id: string): () => void {
  void readTools(store, id);
  return onUpdate((envelope) => {
    if (!targets(store, envelope)) {
      return;
    }
    const event = envelope.event;
    const sections = (event?.payload as { sections?: string[] } | undefined)?.sections ?? [];
    if (envelope.state === "connected" || event?.kind === "resync" || (event?.kind === "snapshot.invalidate" && event.conversation_id === id && (!sections.length || sections.includes("model")))) {
      void readTools(store, id);
    } else if ((event?.kind === "run.started" || event?.kind === "run.finished") && event.conversation_id === id) {
      toolsOf(store, id).pending.value = false;
    }
  });
}

/**
 * setTool turns one tool on or off, one change at a time. It names the tool and
 * what the owner wants, never the whole list, so it cannot undo what another
 * device has changed since the last read.
 */
export function setTool(store: ProfileStore, id: string, name: string, on: boolean, running: boolean): Promise<void> {
  const change = toolsOf(store, id).change.peek();
  return change && change.status !== "failed" ? Promise.resolve() : send(store, id, { name, on, requestID: bridge.requestID() }, running);
}

/** retryTool repeats the change of unknown outcome under its request id, so it cannot apply twice. */
export async function retryTool(store: ProfileStore, id: string, running: boolean): Promise<void> {
  const change = toolsOf(store, id).change.peek();
  if (change?.status === "unknown") {
    await send(store, id, change, running);
  }
}

/** dropTool gives up a change of unknown outcome; what became of it is read, now and when it changes. */
export function dropTool(store: ProfileStore, id: string): void {
  toolsOf(store, id).change.value = null;
  void readTools(store, id);
}

/** seenToolFailure forgets a refusal that the owner has seen. */
export function seenToolFailure(store: ProfileStore, id: string): void {
  const { change } = toolsOf(store, id);
  if (change.peek()?.status === "failed") {
    change.value = null;
  }
}

/** The answers with which the daemon says that it did not do it; after any other failure it may have. */
export const refusals = new Set(["invalid_request", "unauthorized", "forbidden", "read_only", "not_found", "conflict", "too_large", "unsupported"]);

async function send(store: ProfileStore, id: string, { name, on, requestID }: Pick<ToolChange, "name" | "on" | "requestID">, running: boolean): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = toolsOf(store, id);
  const still = (status: ToolChange["status"], message = "") => ({ name, on, requestID, status, message });
  known.change.value = still("sending");
  let left: ToolChange | null = null;
  try {
    const receipt: Receipt = await answered(settle(() => bridge.SetNativeTool(store.profileId, requestID, id, name, on)));
    if (receipt.status === "rejected") {
      left = still("failed", receipt.detail || "Stead refused it.");
    } else if (receipt.status !== "settled") {
      left = still("unknown", "Stead has not confirmed it.");
    }
  } catch (err) {
    const error = err as ApiError;
    left = still(refusals.has(error.code) ? "failed" : "unknown", error.message);
  }
  if (!isCurrent(store)) {
    return;
  }
  // Only a read that starts now shows what the change did.
  known.oldest = ++known.last;
  if (left) {
    known.change.value = left;
  } else if (running) {
    known.pending.value = true;
  }
  await readTools(store, id);
  if (!left && known.change.peek()?.requestID === requestID) {
    known.change.value = null;
  }
}

/** Offer is a list that takes a moment to read. */
interface Offer {
  tools: Signal<NativeTool[] | null>;
  error: Signal<string>;
  looking: Signal<boolean>;
}
interface Offers {
  builtins: Offer;
  connectors: Offer;
}

const offers = new Map<ProfileStore, Offers>();
const offer = (): Offer => ({ tools: signal(null), error: signal(""), looking: signal(false) });

export function offersOf(store: ProfileStore): Offers {
  for (const s of offers.keys()) {
    if (!isCurrent(s)) {
      offers.delete(s);
    }
  }
  let value = offers.get(store);
  if (!value) {
    value = { builtins: offer(), connectors: offer() };
    offers.set(store, value);
  }
  return value;
}

/** The daemon itself gives up after a minute. */
export const lookMs = 75_000;

/** look reads one offer, one read at a time; a failure keeps what an earlier one found. */
async function look(store: ProfileStore, offer: Offer, read: (p: string) => Promise<{ tools: NativeTool[] }>): Promise<void> {
  if (offer.looking.peek() || !isCurrent(store)) {
    return;
  }
  offer.looking.value = true;
  offer.error.value = "";
  try {
    offer.tools.value = (await answered(read(store.profileId), lookMs)).tools;
  } catch (err) {
    offer.error.value = (err as ApiError).message || "No answer.";
  }
  offer.looking.value = false;
}

export const lookForTools = (store: ProfileStore) => look(store, offersOf(store).builtins, bridge.NativeTools);
export const lookForConnectors = (store: ProfileStore) => look(store, offersOf(store).connectors, bridge.NativeConnectors);
