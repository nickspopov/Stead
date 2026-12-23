// Profile-wide background work (spec §3.6): subagent trees, shells and queued
// input, refreshed on the events that change them. One coalescing refresh per
// profile store: a burst of events costs the fetch in flight plus one more, and
// fetches start at most once per workThrottleMs.

import { computed, effect, signal, untracked, type ReadonlySignal, type Signal } from "@preact/signals";
import { unsettled, type ApiError, type Envelope, type Shell, type WorkTree } from "../bridge/types";
import { isStale } from "../bridge/wails";
import { workingRoots } from "../now/model";
import { stateOf } from "../shell/agents";
import { info, retryLater, transient } from "../shell/data";
import { running } from "../shell/state";
import { activeStore, connection, isCurrent, profiles, targets, type ProfileStore } from "../state/profile";
import { ProfileShells, ProfileWork, QueueSnapshot, type QueueItem } from "./api";

export interface WorkData {
  trees: WorkTree[];
  truncated: boolean;
  shells: Shell[];
  /** Pending queued input per conversation id; conversations without items are absent. */
  queues: Record<string, QueueItem[]>;
  loaded: boolean;
  error: string;
  fetchedAt: number | null;
}

interface Entry {
  data: Signal<WorkData>;
  working: ReadonlySignal<ReadonlySet<string>>;
  inFlight: Promise<void> | null;
  again: boolean;
  lastStart: number;
}

export const workThrottleMs = 1500;

const entries = new WeakMap<ProfileStore, Entry>();
const retries = new Set<ProfileStore>();

/** known: after a failed read or while the agent is not running nobody knows what still runs, so nothing is claimed. */
function known(store: ProfileStore, data: WorkData): boolean {
  const profile = profiles.value.find((p) => p.id === store.profileId);
  return !data.error && (!profile || stateOf(profile) === "running");
}

/** liveRoots derives the conversations whose subagents or shells run from data. The set is replaced only when it changes. */
function liveRoots(store: ProfileStore, data: Signal<WorkData>): ReadonlySignal<ReadonlySet<string>> {
  let last: ReadonlySet<string> = new Set();
  return computed(() => {
    const next = known(store, data.value) ? workingRoots(data.value.trees, data.value.shells) : new Set<string>();
    if (next.size !== last.size || [...next].some((id) => !last.has(id))) {
      last = next;
    }
    return last;
  });
}

function entry(store: ProfileStore): Entry {
  let e = entries.get(store);
  if (!e) {
    const data = signal<WorkData>({ trees: [], truncated: false, shells: [], queues: {}, loaded: false, error: "", fetchedAt: null });
    e = { data, working: liveRoots(store, data), inFlight: null, again: false, lastStart: 0 };
    entries.set(store, e);
  }
  return e;
}

export function workData(store: ProfileStore): Signal<WorkData> {
  return entry(store).data;
}

/** workingRootsOf are the conversations with a subagent or shell still running, as far as the last read knows. */
export const workingRootsOf = (store: ProfileStore): ReadonlySet<string> => entry(store).working.value;

/** runningSubagents counts the subagents still running, as far as the last read knows. */
export function runningSubagents(store: ProfileStore): number {
  const data = workData(store).value;
  return known(store, data) ? data.trees.reduce((n, t) => n + t.agents.filter(unsettled).length, 0) : 0;
}

export const capabilities = () => info.value?.capabilities ?? [];

async function load(store: ProfileStore): Promise<void> {
  const caps = capabilities();
  const data = entry(store).data;
  const p = store.profileId;
  try {
    // Queues are read from the snapshots of running and selected conversations,
    // of those the list reports as queued, and of those that still had items,
    // so a drained queue is seen to empty.
    const queued = store.conversations.value.filter((c) => (c.queued ?? 0) > 0).map((c) => c.id);
    const candidates = new Set([...(running.value[p] ?? []), ...queued, ...Object.keys(data.value.queues)]);
    if (store.selected.value) {
      candidates.add(store.selected.value);
    }
    const [work, shells, snapshots] = await Promise.all([
      caps.includes("profile.work") ? ProfileWork(p) : null,
      caps.includes("profile.shells") ? ProfileShells(p) : null,
      caps.includes("queue.items") ? Promise.allSettled([...candidates].map((c) => QueueSnapshot(p, c))) : [],
    ]);
    if (!isCurrent(store)) {
      return;
    }
    const queues: Record<string, QueueItem[]> = {};
    for (const s of snapshots) {
      if (s.status === "fulfilled" && s.value.queue.items.length > 0) {
        queues[s.value.conversation.id] = s.value.queue.items;
      }
    }
    data.value = {
      trees: work?.trees ?? [],
      truncated: !!work?.truncated,
      shells: shells?.shells ?? [],
      queues,
      loaded: true,
      error: "",
      fetchedAt: Date.now(),
    };
  } catch (err) {
    if (!isStale(err) && isCurrent(store)) {
      data.value = { ...data.value, error: (err as ApiError).message ?? String(err) };
      // The event that asked for this read may be the last one for long.
      if (transient.has((err as ApiError).code)) {
        retryLater(retries, store, (s) => void (s === activeStore.value && refreshWork(s)));
      }
    }
  }
}

/**
 * refreshWork refetches the store's work; calls during a fetch or its throttle
 * wait coalesce into one more fetch, so the last event is never lost.
 */
export function refreshWork(store: ProfileStore): Promise<void> {
  const e = entry(store);
  if (e.inFlight) {
    e.again = true;
    return e.inFlight;
  }
  e.inFlight = (async () => {
    do {
      const wait = e.lastStart + workThrottleMs - Date.now();
      if (wait > 0) {
        await new Promise((resolve) => setTimeout(resolve, wait));
      }
      e.again = false;
      e.lastStart = Date.now();
      await load(store);
    } while (e.again);
    e.inFlight = null;
  })();
  return e.inFlight;
}

const refreshKinds = new Set(["child.changed", "shell.changed", "run.started", "run.finished", "resync"]);
const refreshSections = ["work", "shells", "snapshot"];

/** workEnvelope refreshes the active profile's work on the events that change it. */
export function workEnvelope(envelope: Envelope): void {
  const store = activeStore.value;
  const event = envelope.event;
  if (!event || !targets(store, envelope)) {
    return;
  }
  if (event.kind === "snapshot.invalidate") {
    const named = (event.payload as { sections?: string[] } | undefined)?.sections ?? [];
    if (named.length > 0 && !named.some((s) => refreshSections.includes(s))) {
      return;
    }
  } else if (!refreshKinds.has(event.kind)) {
    return;
  }
  void refreshWork(store);
}

/**
 * watchWork loads the active profile's work whenever the profile, Info or the connection changes, and when the
 * set of conversations the list reports as queued changes (the list may arrive after the first load).
 */
export function watchWork(): () => void {
  let last = "";
  return effect(() => {
    const store = activeStore.value;
    const queued = store.conversations.value.filter((c) => (c.queued ?? 0) > 0).map((c) => c.id).join(",");
    const ready = !!info.value && connection.value === "connected";
    const key = `${store.profileId}|${store.generation}|${ready}|${queued}`;
    if (ready && key !== last) {
      untracked(() => void refreshWork(store));
    }
    last = key;
  });
}
