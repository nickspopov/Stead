// Committed memory per profile store (spec §3.4). The tree follows the newest
// committed revision: memory.committed rereads it, so "changed since you last
// opened it" markers appear. The open file keeps the revision it was read at;
// the reader offers "Newer revision · View" instead of replacing it.

import { signal, type Signal } from "@preact/signals";
import type { ApiError, Envelope, MemoryEntry, MemoryFile, MemoryListing, MemoryStat, MemoryStats } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { home, isCurrent, profileStore, type ProfileStore } from "../state/profile";
import { readLocal, writeLocal } from "../state/storage";

export interface MemoryState {
  /** The revision of the tree; "" until the first tree read answers. */
  revision: Signal<string>;
  /** Listings by directory ("" is the root, others without a trailing slash). */
  listings: Signal<Record<string, MemoryListing>>;
  expanded: Signal<string[]>;
  selected: Signal<string | null>;
  file: Signal<MemoryFile | null>;
  error: Signal<string>;
  filter: Signal<string>;
  view: Signal<"rendered" | "source">;
  tab: Signal<"files" | "insights">;
  /** Read statistics at the tree's revision; null until the first answer. */
  stats: Signal<MemoryStats | null>;
  statsLoading: Signal<boolean>;
  statsError: Signal<string>;
  sort: Signal<"popular" | "recent">;
  unread: Signal<boolean>;
  /** Only the newest request of each kind may land. */
  treeSeq: number;
  pendingTree?: Promise<void>;
  statsSeq: number;
}

const states = new WeakMap<ProfileStore, MemoryState>();

export function memoryState(store: ProfileStore): MemoryState {
  let s = states.get(store);
  if (!s) {
    s = {
      revision: signal(""),
      listings: signal({}),
      expanded: signal([]),
      selected: signal(null),
      file: signal(null),
      error: signal(""),
      filter: signal(""),
      view: signal("rendered"),
      tab: signal("files"),
      stats: signal(null),
      statsLoading: signal(false),
      statsError: signal(""),
      sort: signal("popular"),
      unread: signal(false),
      treeSeq: 0,
      statsSeq: 0,
    };
    states.set(store, s);
  }
  return s;
}

// "Last opened" per file, kept locally (spec §3.4): last_edited (unix seconds)
// of the version the owner opened. A file never opened compares with since,
// the moment this profile's memory was first shown.
interface Seen {
  since: number;
  files: Record<string, number>;
}

export const seenKey = "stead.memory.seen.v1";

function readSeen(): Record<string, Seen> {
  try {
    return JSON.parse(readLocal(seenKey) || "{}");
  } catch {
    return {};
  }
}

const seen = signal<Record<string, Seen>>(readSeen());

const seenID = (store: ProfileStore) => `${home.value?.home ?? ""}/${store.profileId}`;

function writeSeen(store: ProfileStore, next: Seen): void {
  seen.value = { ...seen.value, [seenID(store)]: next };
  writeLocal(seenKey, JSON.stringify(seen.value));
}

/** changed: the entry was edited after the owner last opened it (or, never opened, after memory was first shown). */
export function changed(store: ProfileStore, entry: MemoryEntry): boolean {
  const s = seen.value[seenID(store)];
  return !!s && !entry.directory && (entry.last_edited ?? 0) > (s.files[entry.path] ?? s.since);
}

/** entryOf also covers files opened from Insights beyond the directory listing limit. */
export function entryOf(store: ProfileStore, path: string): MemoryEntry | undefined {
  for (const listing of Object.values(memoryState(store).listings.value)) {
    const e = listing.entries.find((x) => x.path === path);
    if (e) {
      return e;
    }
  }
  const stat = statOf(store, path);
  return stat && { path, directory: false, last_edited: stat.last_edited };
}

function markOpened(store: ProfileStore, path: string): void {
  const s = seen.value[seenID(store)];
  const last = entryOf(store, path)?.last_edited;
  if (s && last !== undefined && last > (s.files[path] ?? s.since)) {
    writeSeen(store, { ...s, files: { ...s.files, [path]: last } });
  }
}

const message = (err: unknown) => (err as ApiError)?.message ?? String(err);

/** dirOf turns a directory entry path ("people/") into the tree route's dir ("people"). */
export const dirOf = (path: string) => path.replace(/\/$/, "");

/** indexPath is the MEMORY.md of a directory, which the tree shows as its index. */
export const indexPath = (dir: string) => (dir ? `${dir}/MEMORY.md` : "MEMORY.md");

// Every read checks after its await that the store and the revision it was
// issued for are still current; a newer tree in between makes the answer stale.
function current(store: ProfileStore, revision: string): boolean {
  return isCurrent(store) && memoryState(store).revision.value === revision;
}

/** loadMemory reads the tree at the newest revision once; later commits reread it themselves. */
export async function loadMemory(store: ProfileStore): Promise<void> {
  const s = memoryState(store);
  if (!s.revision.value) {
    await (s.pendingTree ?? refreshTree(store));
    // A commit can supersede the shared initial request while it is in flight.
    while (!s.revision.value && s.pendingTree) {
      await s.pendingTree;
    }
  }
}

async function readDir(store: ProfileStore, revision: string, dir: string): Promise<void> {
  const s = memoryState(store);
  try {
    const listing = await bridge.MemoryTree(store.profileId, revision, dir);
    if (current(store, revision)) {
      s.listings.value = { ...s.listings.value, [dir]: listing };
    }
  } catch (err) {
    if (current(store, revision) && !bridge.isStale(err)) {
      s.error.value = message(err);
    }
  }
}

/** refreshTree reads the root at the newest revision and rereads the open directories; the open file stays. */
export function refreshTree(store: ProfileStore): Promise<void> {
  const s = memoryState(store);
  const seq = ++s.treeSeq;
  s.pendingTree = readTree(store, seq).finally(() => {
    if (seq === s.treeSeq) s.pendingTree = undefined;
  });
  return s.pendingTree;
}

async function readTree(store: ProfileStore, seq: number): Promise<void> {
  const s = memoryState(store);
  try {
    const root = await bridge.MemoryTree(store.profileId, "", "");
    if (!isCurrent(store) || seq !== s.treeSeq) {
      return;
    }
    if (!seen.value[seenID(store)]) {
      writeSeen(store, { since: Math.floor(Date.now() / 1000), files: {} });
    }
    if (root.revision !== s.revision.value) {
      // Statistics of another revision could open paths the new tree lacks.
      s.stats.value = null;
      s.statsError.value = "";
    }
    s.revision.value = root.revision;
    s.listings.value = { "": root };
    s.error.value = "";
    void refreshStats(store);
    await Promise.all(s.expanded.value.map((dir) => readDir(store, root.revision, dir)));
  } catch (err) {
    if (seq === s.treeSeq && isCurrent(store) && !bridge.isStale(err)) {
      s.error.value = message(err);
    }
  }
}

export async function toggleDir(store: ProfileStore, dir: string): Promise<void> {
  const s = memoryState(store);
  if (s.expanded.value.includes(dir)) {
    s.expanded.value = s.expanded.value.filter((d) => d !== dir);
    return;
  }
  s.expanded.value = [...s.expanded.value, dir];
  if (!s.listings.value[dir]) {
    await readDir(store, s.revision.value, dir);
  }
}

/** selectFile reads path at the tree's revision and records it as opened. */
export async function selectFile(store: ProfileStore, path: string): Promise<void> {
  const s = memoryState(store);
  const revision = s.revision.value;
  s.tab.value = "files";
  s.selected.value = path;
  s.file.value = null;
  s.error.value = "";
  try {
    const file = await bridge.MemoryFile(store.profileId, revision, path);
    if (current(store, revision) && s.selected.value === path) {
      s.file.value = file;
      markOpened(store, path);
    }
  } catch (err) {
    if (current(store, revision) && s.selected.value === path && !bridge.isStale(err)) {
      s.error.value = message(err);
    }
  }
}

/** openMemoryFile loads the tree if needed and opens path (the /memory command, previews). */
export async function openMemoryFile(store: ProfileStore, path: string): Promise<void> {
  await loadMemory(store);
  if (isCurrent(store) && memoryState(store).revision.value) await selectFile(store, path);
}

/** newerFile: the open file was read at an older revision and has changed since. */
export function newerFile(store: ProfileStore): boolean {
  const s = memoryState(store);
  const file = s.file.value;
  const entry = file && entryOf(store, file.path);
  return !!file && !!entry && file.revision !== s.revision.value && changed(store, entry);
}

/** refreshStats reads the statistics at the tree's revision; the shown ones stay until the answer lands. */
export async function refreshStats(store: ProfileStore): Promise<void> {
  const s = memoryState(store);
  const revision = s.revision.value;
  if (!revision) {
    return;
  }
  const seq = ++s.statsSeq;
  s.statsLoading.value = true;
  try {
    const stats = await bridge.MemoryStats(store.profileId, revision);
    if (current(store, revision) && seq === s.statsSeq) {
      s.stats.value = stats;
      s.statsError.value = "";
    }
  } catch (err) {
    if (current(store, revision) && seq === s.statsSeq && !bridge.isStale(err)) {
      s.statsError.value = message(err);
    }
  } finally {
    if (seq === s.statsSeq) {
      s.statsLoading.value = false;
    }
  }
}

/** statOf finds a file's read statistics in the loaded stats. */
export function statOf(store: ProfileStore, path: string): MemoryStat | undefined {
  return memoryState(store).stats.value?.entries.find((e) => e.path === path);
}

/** showTab switches between Files and Insights and rereads the statistics. */
export function showTab(store: ProfileStore, tab: "files" | "insights"): void {
  memoryState(store).tab.value = tab;
  void refreshStats(store);
}

/** memoryEnvelope rereads the tree of a loaded store when memory.committed names another revision. */
export function memoryEnvelope(envelope: Envelope): void {
  const event = envelope.event;
  if (event?.kind !== "memory.committed" || !event.profile_id) {
    return;
  }
  const store = profileStore(event.profile_id);
  if (store.generation !== envelope.generation) {
    return;
  }
  const s = memoryState(store);
  const revision = (event.payload as { revision?: string } | undefined)?.revision ?? "";
  if (s.treeSeq && (!revision || revision !== s.revision.value)) {
    void refreshTree(store);
  }
}
