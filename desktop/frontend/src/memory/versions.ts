// File History of the Memory page: read-only versions of the open file from
// Git, pinned to the revision the file was read at. Pages of versions load on
// request ("Show older versions"); a selected version is read beside its
// previous version and compared on the client (diff.ts). Nothing here writes.

import { signal, type Signal } from "@preact/signals";
import type { ApiError, MemoryVersion, MemoryVersionPair } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { isCurrent, type ProfileStore } from "../state/profile";

export const historyPage = 50;

export interface HistoryState {
  /** The reader shows History instead of the file. */
  open: Signal<boolean>;
  /** The revision and path the versions belong to; "" until loaded. */
  revision: Signal<string>;
  path: Signal<string>;
  versions: Signal<MemoryVersion[]>;
  next: Signal<string>;
  loading: Signal<boolean>;
  error: Signal<string>;
  /** The selected version's commit. */
  selected: Signal<string>;
  pair: Signal<MemoryVersionPair | null>;
  pairLoading: Signal<boolean>;
  pairError: Signal<string>;
  view: Signal<"changes" | "full">;
  /** Expanded unchanged runs of the shown comparison, by first line index. */
  expanded: Signal<number[]>;
  seq: number;
  pairSeq: number;
}

const states = new WeakMap<ProfileStore, HistoryState>();

export function historyState(store: ProfileStore): HistoryState {
  let s = states.get(store);
  if (!s) {
    s = {
      open: signal(false),
      revision: signal(""),
      path: signal(""),
      versions: signal([]),
      next: signal(""),
      loading: signal(false),
      error: signal(""),
      selected: signal(""),
      pair: signal(null),
      pairLoading: signal(false),
      pairError: signal(""),
      view: signal("changes"),
      expanded: signal([]),
      seq: 0,
      pairSeq: 0,
    };
    states.set(store, s);
  }
  return s;
}

const message = (err: unknown) => (err as ApiError)?.message ?? String(err);

/** not_found covers every history failure on purpose (the server does not say why), so its message names no cause. */
const unavailable = (err: unknown) => (err as ApiError)?.code === "not_found";

/** loadHistory reads the first page for path at revision unless it is already loaded, and selects the newest version. */
export async function loadHistory(store: ProfileStore, revision: string, path: string): Promise<void> {
  const s = historyState(store);
  if (s.revision.value === revision && s.path.value === path && (s.versions.value.length || s.loading.value) && !s.error.value) {
    return;
  }
  const seq = ++s.seq;
  ++s.pairSeq;
  s.revision.value = revision;
  s.path.value = path;
  s.versions.value = [];
  s.next.value = "";
  s.error.value = "";
  s.selected.value = "";
  s.pair.value = null;
  s.pairError.value = "";
  s.pairLoading.value = false;
  s.expanded.value = [];
  await readPage(store, seq, "");
  const first = s.versions.value[0];
  if (seq === s.seq && first && !s.selected.value) {
    await selectVersion(store, first.commit);
  }
}

/** loadOlder reads the next page after the loaded versions. */
export async function loadOlder(store: ProfileStore): Promise<void> {
  const s = historyState(store);
  if (!s.next.value || s.loading.value) return;
  await readPage(store, s.seq, s.next.value);
}

async function readPage(store: ProfileStore, seq: number, cursor: string): Promise<void> {
  const s = historyState(store);
  const revision = s.revision.value;
  const path = s.path.value;
  s.loading.value = true;
  try {
    const page = await bridge.MemoryHistory(store.profileId, revision, path, cursor, historyPage);
    if (!isCurrent(store) || seq !== s.seq) return;
    // Pages are pinned to the revision: a repeated commit can only come from a retried page.
    const known = new Set(s.versions.value.map((v) => v.commit));
    s.versions.value = [...s.versions.value, ...page.versions.filter((v) => !known.has(v.commit))];
    s.next.value = page.next_cursor ?? "";
    s.error.value = "";
  } catch (err) {
    if (isCurrent(store) && seq === s.seq && !bridge.isStale(err)) {
      const reason = unavailable(err) ? "History is unavailable for this file at this revision." : message(err);
      s.error.value = cursor ? `Could not load older versions: ${reason}` : unavailable(err) ? reason : `Could not load history: ${reason}`;
    }
  } finally {
    if (seq === s.seq) s.loading.value = false;
  }
}

/** selectVersion reads the version beside its previous version. */
export async function selectVersion(store: ProfileStore, commit: string): Promise<void> {
  const s = historyState(store);
  if (s.selected.value === commit && (s.pair.value || s.pairLoading.value)) return;
  const seq = ++s.pairSeq;
  s.selected.value = commit;
  s.pair.value = null;
  s.pairError.value = "";
  s.pairLoading.value = true;
  s.expanded.value = [];
  try {
    const pair = await bridge.MemoryVersion(store.profileId, s.revision.value, commit, s.path.value);
    if (isCurrent(store) && seq === s.pairSeq) s.pair.value = pair;
  } catch (err) {
    if (isCurrent(store) && seq === s.pairSeq && !bridge.isStale(err)) s.pairError.value = message(err);
  } finally {
    if (seq === s.pairSeq) s.pairLoading.value = false;
  }
}

/** retryHistory rereads after a failure: the page list, or the selected version. */
export function retryHistory(store: ProfileStore): void {
  const s = historyState(store);
  if (s.error.value && s.versions.value.length) {
    // An older page failed: the loaded versions stay.
    s.error.value = "";
    void loadOlder(store);
  } else if (s.error.value) {
    s.error.value = "";
    void loadHistory(store, s.revision.value, s.path.value);
  } else if (s.pairError.value && s.selected.value) {
    const commit = s.selected.value;
    s.selected.value = "";
    void selectVersion(store, commit);
  }
}

/** showHistory opens or closes History for the open file. */
export function showHistory(store: ProfileStore, open: boolean, revision?: string, path?: string): void {
  const s = historyState(store);
  s.open.value = open;
  if (open && revision && path) void loadHistory(store, revision, path);
}

/** toggleGap expands or folds an unchanged run of the shown comparison. */
export function toggleGap(store: ProfileStore, from: number): void {
  const s = historyState(store);
  s.expanded.value = s.expanded.value.includes(from) ? s.expanded.value.filter((f) => f !== from) : [...s.expanded.value, from];
}
