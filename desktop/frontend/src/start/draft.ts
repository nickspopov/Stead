// What the start screen holds until Send: the text (kept across reloads), the
// folder, the model and the files. It lives here, not in the component, so a
// look at another conversation loses nothing.

import { signal } from "@preact/signals";
import type { ModelSelection } from "../bridge/types";
import { homeScope, type ProfileStore } from "../state/profile";
import { readLocal, removeLocal, writeLocal } from "../state/storage";

/** HeldFile waits for a conversation to be staged in: a pasted file, or a path (on the web a key) that StageDropped accepts. */
export interface HeldFile {
  readonly key: number;
  readonly name: string;
  readonly source: File | string;
  /** A data URL of a pasted image. */
  readonly preview?: string;
}

interface Draft {
  /** The working directory; "" is the home folder. */
  readonly folder: string;
  /** null is the agent's default model. */
  readonly model: ModelSelection | null;
  readonly files: readonly HeldFile[];
  /** Why a file was not taken. */
  readonly fileError: string;
  /** The message is on its way; a screen opened again meanwhile cannot send it twice. */
  readonly busy: boolean;
}

const blank = { folder: "", model: null, files: [], fileError: "" };
const empty: Draft = { ...blank, busy: false };
const drafts = signal<Record<string, Draft>>({});
const textKey = (store: ProfileStore) => `stead.start.v1/${homeScope(store.profileId)}`;

export const startDraft = (store: ProfileStore): Draft => drafts.value[homeScope(store.profileId)] ?? empty;

export function updateStart(store: ProfileStore, change: Partial<Draft>): void {
  drafts.value = { ...drafts.value, [homeScope(store.profileId)]: { ...startDraft(store), ...change } };
}

export const startText = (store: ProfileStore) => readLocal(textKey(store));

export function setStartText(store: ProfileStore, text: string): void {
  if (text) writeLocal(textKey(store), text);
  else removeLocal(textKey(store));
}

export function clearStart(store: ProfileStore): void {
  setStartText(store, "");
  updateStart(store, blank);
}

/** beginStart takes the folder of the conversation the owner comes from, unless a draft is waiting with its own. */
export function beginStart(store: ProfileStore, folder: string): void {
  if (!startText(store).trim() && !startDraft(store).files.length) {
    updateStart(store, { ...blank, folder });
  }
}
