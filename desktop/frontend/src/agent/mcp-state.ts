// The MCP servers of an agent and their tools, with one switch change at a time.
// As with the claude CLI's own tools, only what was read is shown, and reads
// that started before a change ended are dropped.

import { signal, type Signal } from "@preact/signals";
import * as cap from "../bridge/capabilities";
import { onUpdate } from "../bridge/events";
import type { ApiError } from "../bridge/types";
import { answered } from "../picker/state";
import { lookMs, refusals } from "../picker/tools";
import { isCurrent, targets, type ProfileStore } from "../state/profile";

/** Looked is the last look at one server. */
export interface Looked {
  tools: cap.MCPTool[] | null;
  revision: string;
  /** The connection's revision when the look began; with another one now, the tools are out of date. */
  of: string;
  error: string;
  looking: boolean;
}

export interface MCPChange {
  target: cap.MCPTarget;
  on: boolean;
  revision: string;
  status: "sending" | "unknown" | "failed";
  message: string;
}

interface Known {
  connections: Signal<cap.MCPConnection[] | null>;
  error: Signal<string>;
  reading: Signal<boolean>;
  readAt: Signal<number | null>;
  looked: Signal<Record<string, Looked>>;
  change: Signal<MCPChange | null>;
  /** The number of the last read or end of a change; reads below oldest are too old to show. */
  last: number;
  oldest: number;
  /** The last look begun per server; the answer of an earlier one is dropped. */
  looks: Record<string, number>;
}

const agents = new Map<ProfileStore, Known>();

export function mcpOf(store: ProfileStore): Known {
  for (const s of agents.keys()) {
    if (!isCurrent(s)) {
      agents.delete(s);
    }
  }
  let known = agents.get(store);
  if (!known) {
    known = { connections: signal(null), error: signal(""), reading: signal(false), readAt: signal(null), looked: signal({}), change: signal(null), last: 0, oldest: 0, looks: {} };
    agents.set(store, known);
  }
  return known;
}

const messageOf = (err: unknown) => (err as ApiError).message || "Stead did not answer.";
/** Servers asked at the same time, so that some that do not answer leave the web page connections for the rest. */
const atOnce = 3;

/** readMCP shows the servers at once and then looks at each that is on: at all of them, or only where something is new. */
export async function readMCP(store: ProfileStore, all = false): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = mcpOf(store);
  const number = ++known.last;
  known.reading.value = true;
  let connections: cap.MCPConnection[] | null = null;
  let error = "";
  try {
    connections = (await answered(cap.MCPConnections(store.profileId))).connections;
  } catch (err) {
    error = messageOf(err);
  }
  if (!isCurrent(store) || number < known.oldest || (!connections && number < known.last)) {
    return;
  }
  known.oldest = number;
  known.reading.value = number < known.last;
  known.error.value = error;
  if (!connections) {
    return;
  }
  known.connections.value = connections;
  known.readAt.value = Date.now();
  settleChange(known);
  const due = connections.filter((c) => c.status !== "disabled" && (all || known.looked.peek()[c.id]?.of !== c.revision));
  const next = async (): Promise<void> => {
    const id = due.shift()?.id;
    if (id) {
      const c = known.connections.peek()?.find((x) => x.id === id); // as it is by now
      if (c && c.status !== "disabled") {
        await lookAt(store, c);
      }
      await next();
    }
  };
  await Promise.all(Array.from({ length: atOnce }, next));
}

/** lookAt asks one server for its tools; a failure keeps what an earlier look found. */
export async function lookAt(store: ProfileStore, { id, revision: of }: cap.MCPConnection): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = mcpOf(store);
  const number = (known.looks[id] = (known.looks[id] ?? 0) + 1);
  const show = (over: Partial<Looked>) => {
    const before = known.looked.peek()[id] ?? { tools: null, revision: "", of: "", error: "", looking: false };
    known.looked.value = { ...known.looked.peek(), [id]: { ...before, ...over } };
  };
  show({ looking: true });
  let found: Partial<Looked>;
  try {
    const { tools, revision } = await answered(cap.MCPTools(store.profileId, id), lookMs);
    found = { tools, revision, of, error: "" };
  } catch (err) {
    found = { of, error: messageOf(err) };
  }
  if (isCurrent(store) && number === known.looks[id]) {
    show({ ...found, looking: false });
    settleChange(known);
  }
}

/** watchMCP reads now and whenever the switches may have changed, on this or another device. */
export function watchMCP(store: ProfileStore): () => void {
  void readMCP(store, true);
  return onUpdate((envelope) => {
    if (!targets(store, envelope)) {
      return;
    }
    const event = envelope.event;
    const sections = (event?.payload as { sections?: string[] } | undefined)?.sections ?? [];
    if (envelope.state === "connected" || event?.kind === "resync" || (event?.kind === "snapshot.invalidate" && sections.includes("mcp"))) {
      void readMCP(store);
    }
  });
}

/** isOn is whether the target is wholly on or wholly off as last read, or null when that is not known. */
function isOn(known: Known, { connection, tool, group }: cap.MCPTarget): boolean | null {
  const c = known.connections.peek()?.find((x) => x.id === connection);
  if (!c) {
    return null;
  }
  if (!tool && !group) {
    return c.status !== "disabled";
  }
  const looked = known.looked.peek()[connection];
  const tools = looked && looked.of === c.revision && !looked.error ? (looked.tools ?? []).filter((t) => (tool ? t.name === tool : t.group === group)) : [];
  return tools.length && tools.every((t) => t.on === tools[0].on) ? tools[0].on : null;
}

/** settleChange forgets a change that turns out to be as the owner wants it: only its answer was lost. */
function settleChange(known: Known) {
  const change = known.change.peek();
  if (change && change.status !== "sending" && isOn(known, change.target) === change.on) {
    known.change.value = null;
  }
}

/** switchMCP turns one tool, group or server on or off, one change at a time. */
export function switchMCP(store: ProfileStore, target: cap.MCPTarget, on: boolean): Promise<void> {
  const known = mcpOf(store);
  const change = known.change.peek();
  const own = target.tool || target.group ? known.looked.peek()[target.connection] : known.connections.peek()?.find((c) => c.id === target.connection);
  return !own || (change && change.status !== "failed") ? Promise.resolve() : send(store, { target, on, revision: own.revision });
}

/** retryMCP repeats the change of unknown outcome with its revision, so it cannot apply twice. */
export async function retryMCP(store: ProfileStore): Promise<void> {
  const change = mcpOf(store).change.peek();
  if (change?.status === "unknown") {
    await send(store, change, true);
  }
}

/** dropMCP forgets a refusal, or gives up a change of unknown outcome; what became of it is read. */
export function dropMCP(store: ProfileStore): void {
  mcpOf(store).change.value = null;
  void readMCP(store);
}

async function send(store: ProfileStore, { target, on, revision }: Pick<MCPChange, "target" | "on" | "revision">, again = false): Promise<void> {
  if (!isCurrent(store)) {
    return;
  }
  const known = mcpOf(store);
  const still = (status: MCPChange["status"], message = ""): MCPChange => ({ target, on, revision, status, message });
  known.change.value = still("sending");
  let left: MCPChange | null = null;
  try {
    await answered(cap.SwitchMCP(store.profileId, { ...target, on, revision }));
  } catch (err) {
    // A conflict of the repeated request may come from the first one: it says nothing about that.
    const { code } = err as ApiError;
    left = still(refusals.has(code) && !(again && code === "conflict") ? "failed" : "unknown", messageOf(err));
  }
  if (!isCurrent(store)) {
    return;
  }
  // Only reads that start now show what the change did.
  known.oldest = ++known.last;
  known.looks[target.connection] = (known.looks[target.connection] ?? 0) + 1;
  const looked = known.looked.peek()[target.connection];
  if (looked) {
    known.looked.value = { ...known.looked.peek(), [target.connection]: { ...looked, of: "" } }; // also after a refusal: its tools may be others now
  }
  if (left) {
    known.change.value = left;
  }
  const sent = known.change.peek();
  await readMCP(store);
  if (!left && known.change.peek() === sent) {
    known.change.value = null;
  }
}
