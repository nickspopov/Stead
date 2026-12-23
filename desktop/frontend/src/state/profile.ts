// Per-profile stores, keyed by (connection generation, profile id). A new
// generation discards every store, so nothing from an earlier attach can be
// written into the state of a later one.

import { computed, signal, type Signal } from "@preact/signals";
import { generation } from "../bridge/events";
import type { Conversation, Envelope, HomeState, Profile, Snapshot } from "../bridge/types";

export interface ProfileStore {
  readonly generation: number;
  readonly profileId: string;
  conversations: Signal<Conversation[]>;
  selected: Signal<string | null>;
  /** Subagent conversations opened under the selected root, outermost first; the last one is on screen. */
  childPath: Signal<Conversation[]>;
  snapshot: Signal<Snapshot | null>;
  error: Signal<string>;
  /** Imported read-only history, paged in by the sidebar; next is the cursor of the next page. */
  archives: Signal<{ rows: Conversation[]; next: string; loaded: boolean; loading: boolean }>;
  /** The header of the last archive conversation opened; it is on screen while selected names it. */
  archive: Signal<Conversation | null>;
}

export const home = signal<HomeState | null>(null);
export const connection = signal<"" | "connected" | "reconnecting">("");
export const profiles = signal<Profile[]>([]);
export const activeProfileId = signal("default");

let stores = new Map<string, ProfileStore>();
let storesGeneration = -1;

/** profileStore returns the store of profileId for the current generation. */
export function profileStore(profileId: string): ProfileStore {
  if (storesGeneration !== generation.value) {
    stores = new Map();
    storesGeneration = generation.value;
  }
  let store = stores.get(profileId);
  if (!store) {
    store = {
      generation: storesGeneration,
      profileId,
      conversations: signal([]),
      selected: signal(null),
      childPath: signal([]),
      snapshot: signal(null),
      error: signal(""),
      archives: signal({ rows: [], next: "", loaded: false, loading: false }),
      archive: signal(null),
    };
    stores.set(profileId, store);
  }
  return store;
}

/** homeScope keys per-profile local state so two homes or roots with the same profile id never share it. */
export const homeScope = (profileId: string) => JSON.stringify([home.value?.home ?? "", profileId]);

export const activeStore = computed(() => {
  generation.value;
  return profileStore(activeProfileId.value);
});

/** isCurrent is false once the store's generation is gone. Writers check it after every await. */
export function isCurrent(store: ProfileStore): boolean {
  return store.generation === generation.value && stores.get(store.profileId) === store;
}

/** requireCurrent throws before a call that would go to a home attached since. */
export function requireCurrent(store: ProfileStore): void {
  if (!isCurrent(store)) {
    throw new Error("The connection changed before the message was sent. Send it again.");
  }
}

/**
 * targets tells whether an envelope belongs to store: same generation, and the
 * same profile unless the envelope concerns the whole stream (no profile_id:
 * connection states and resync).
 */
export function targets(store: ProfileStore, envelope: Envelope): boolean {
  return isCurrent(store) && envelope.generation === store.generation && (!envelope.profile_id || envelope.profile_id === store.profileId);
}
