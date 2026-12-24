// The claude CLI's own tools: which ones a conversation has, and which ones the
// CLI and the owner's Claude account offer. As with the context sizes, only
// reads are shown: they are numbered by their start, and one that started
// before the read shown last, or before a change ended, is dropped.

import { signal, type Signal } from "@preact/signals";
import { onUpdate } from "../bridge/events";
import type { ApiError, NativeTool, Receipt } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { isCurrent, targets, type ProfileStore } from "../state/profile";
import { answered, keyed, type ByConversation } from "./state";

/** Only conversations on this provider have native tools. */
export const nativeProvider = "claude-cli";
export const connectorPrefix = "claude.ai ";

/** ToolChange is one tool turned on or off that is not confirmed yet. */
export interface ToolChange {
  name: string;
  /** The whole list as sent. */
  tools: string[];
  status: "sending" | "unknown" | "failed";
  message: string;
  requestID: string;
}

interface Known {
  /** As last read; null while it is not known. */
  tools: Signal<string[] | null>;
  /** Why it is not known. */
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

const same = (a: string[], b: string[]) => a.length === b.length && a.every((name) => b.includes(name));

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
    tools = (await answered(bridge.Snapshot(store.profileId, id, 1))).conversation.native_tools ?? [];
  } catch (err) {
    error = (err as ApiError).message || "Stead did not answer.";
  }
  if (!isCurrent(store) || number < known.oldest || (!tools && number < known.last)) {
    return; // a failure says nothing when a newer read is on its way
  }
  known.oldest = number;
  known.tools.value = tools;
  known.error.value = error;
  const change = known.change.peek();
  if (tools && change?.status === "unknown" && same(change.tools, tools)) {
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

/** toggleTool turns one tool on or off, one change at a time, in the list last read. */
export function toggleTool(store: ProfileStore, id: string, name: string, running: boolean): Promise<void> {
  const known = toolsOf(store, id);
  const now = known.tools.peek();
  const change = known.change.peek();
  if (!now || (change && change.status !== "failed")) {
    return Promise.resolve();
  }
  const tools = now.includes(name) ? now.filter((n) => n !== name) : [...now, name];
  return send(store, id, { name, tools, requestID: bridge.requestID() }, running);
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

async function send(store: ProfileStore, id: string, { name, tools, requestID }: Pick<ToolChange, "name" | "tools" | "requestID">, running: boolean): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = toolsOf(store, id);
  known.change.value = { name, tools, requestID, status: "sending", message: "" };
  let left: ToolChange | null = null;
  try {
    const receipt: Receipt = await answered(settle(() => bridge.SetNativeTools(store.profileId, requestID, id, tools)));
    if (receipt.status === "pending") {
      left = { name, tools, requestID, status: "unknown", message: "Stead has not confirmed it." };
    } else if (receipt.status === "rejected") {
      left = { name, tools, requestID, status: "failed", message: receipt.detail || "Stead refused it." };
    }
  } catch (err) {
    const error = err as ApiError;
    left = { name, tools, requestID, status: keepRequestID(error) ? "unknown" : "failed", message: error.message };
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
  if (left?.status === "unknown") {
    known.tools.value = null;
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

/** look reads one offer, one read at a time; a failure keeps what an earlier one found. */
async function look(store: ProfileStore, offer: Offer, read: (p: string) => Promise<{ tools: NativeTool[] }>): Promise<void> {
  if (offer.looking.peek() || !isCurrent(store)) {
    return;
  }
  offer.looking.value = true;
  offer.error.value = "";
  try {
    offer.tools.value = (await read(store.profileId)).tools;
  } catch (err) {
    offer.error.value = (err as ApiError).message || "No answer.";
  }
  offer.looking.value = false;
}

export const lookForTools = (store: ProfileStore) => look(store, offersOf(store).builtins, bridge.NativeTools);
export const lookForConnectors = (store: ProfileStore) => look(store, offersOf(store).connectors, bridge.NativeConnectors);
