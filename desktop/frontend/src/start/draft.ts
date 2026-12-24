// What the start screen holds until the host has taken its message: the text,
// the folder, the model, the files, and the creation it has asked for. It is
// kept by home and agent, not in the component, so neither a look elsewhere nor
// a late answer can lose or misplace it. Everything but the files survives a
// reload. A message that was posted without a known outcome cannot be changed:
// the owner sends it again as it is, or gives it up and has a new one.

import { signal } from "@preact/signals";
import type { CreateConversationPayload, ModelSelection } from "../bridge/types";
import type { StagedAttachment } from "../media/bridge";
import { homeScope, type ProfileStore } from "../state/profile";
import { readLocal, removeLocal, writeLocal } from "../state/storage";

/** HeldFile waits for a conversation to be staged in: a pasted file, or a path (on the web a key) that StageDropped accepts. */
export interface HeldFile {
  readonly key: number;
  readonly name: string;
  readonly source: File | string;
  /** A data URL of a pasted image. */
  readonly preview?: string;
  /** Its copy in a conversation; a path can be staged only once. */
  readonly staged?: { readonly conversation: string; readonly file: StagedAttachment };
}

/** Attempt is the conversation.create of the message. It is saved before it is posted, so that a retry, also after a reload, cannot create twice; one that was refused can be asked again under its id. */
export interface Attempt {
  /** What the conversation is named after. */
  readonly about: string;
  /** The folder, the model and the tools, as JSON. */
  readonly choice: string;
  readonly request: string;
  readonly payload: CreateConversationPayload;
  /** The conversation, once the host has confirmed it. */
  readonly created?: string;
  /** The message as it was posted there, until its outcome is known: Send posts the same one again, so it cannot arrive twice. */
  readonly input?: { readonly request: string; readonly text: string; readonly attachments: readonly string[]; readonly goal?: boolean };
}

interface Draft {
  readonly text: string;
  /** The working directory; "" is the home folder. */
  readonly folder: string;
  /** null is the agent's default model. */
  readonly model: ModelSelection | null;
  /** The claude CLI's own tools; they wait here while another provider is chosen. */
  readonly tools: readonly string[];
  readonly files: readonly HeldFile[];
  /** Why a file was not taken. */
  readonly fileError: string;
  /** Why the message is still here. */
  readonly error: string;
  readonly attempt: Attempt | null;
  /** The draft had files before a reload. */
  readonly lost: boolean;
  /** The message is on its way; a screen opened again meanwhile cannot send it twice. */
  readonly busy: boolean;
}

type Saved = Pick<Draft, "text" | "folder" | "model" | "tools" | "attempt" | "lost">;

const blank = { text: "", folder: "", model: null, tools: [], files: [], fileError: "", error: "", attempt: null, lost: false };
const drafts = signal<Record<string, Draft>>({});
const loaded = new Map<string, Draft>();
const storageKey = (scope: string) => `stead.start.v2/${scope}`;

/** startScope names the draft of an agent in the home attached now. Take it once per gesture: another home can be attached before an answer. */
export const startScope = (store: ProfileStore) => homeScope(store.profileId);

function load(scope: string): Draft {
  let draft = loaded.get(scope);
  if (!draft) {
    const raw = readLocal(storageKey(scope));
    draft = { ...blank, ...(raw ? (JSON.parse(raw) as Saved) : {}), busy: false };
    loaded.set(scope, draft);
  }
  return draft;
}

export const startDraft = (scope: string): Draft => drafts.value[scope] ?? load(scope);

/** updateStart returns false when the change could not be saved; it then holds until a reload. */
export function updateStart(scope: string, change: Partial<Draft>): boolean {
  const next = { ...startDraft(scope), ...change };
  drafts.value = { ...drafts.value, [scope]: next };
  const { text, folder, model, tools, attempt, files } = next;
  const lost = next.lost || files.length > 0;
  if (!text && !attempt && !lost) {
    removeLocal(storageKey(scope));
    return true;
  }
  return writeLocal(storageKey(scope), JSON.stringify({ text, folder, model, tools, attempt, lost } satisfies Saved));
}

/** editStart is a change by the owner's hand; a locked message takes none, whichever way it comes. Without text and files he has given the message up, and its attempt with it. */
export function editStart(scope: string, change: Partial<Draft>): void {
  if (locked(startDraft(scope))) {
    return;
  }
  const { text, files } = { ...startDraft(scope), ...change };
  updateStart(scope, text.trim() || files.length ? change : { ...change, attempt: null, lost: false, error: "" });
}

/** locked: the message is on its way, or it is not known whether it arrived. */
export const locked = ({ busy, attempt }: Draft) => busy || !!attempt?.input;

export const canSend = ({ text, files, attempt }: Draft) => !!text.trim() || files.length > 0 || !!attempt?.input;

/**
 * release ends the posted message: what is on the screen can be changed and is
 * sent as a new one. The host may have used up its copies of the files, so they
 * are staged again; a path was good for one copy and has to be attached again.
 */
export function release(scope: string, attempt: Attempt | null): void {
  const { files, lost } = startDraft(scope);
  const kept = files.filter((f) => !f.staged || typeof f.source !== "string").map((f) => ({ ...f, staged: undefined }));
  updateStart(scope, { attempt: attempt && { ...attempt, input: undefined }, files: kept, lost: lost || kept.length < files.length });
}

/** clearStart empties the draft; busy stays with the send that set it. */
export const clearStart = (scope: string) => updateStart(scope, blank);

/** beginStart takes the folder of the conversation the owner comes from, unless a draft is waiting with its own. */
export function beginStart(store: ProfileStore, folder: string): void {
  const scope = startScope(store);
  const { text, files, lost, busy } = startDraft(scope);
  if (!text.trim() && !files.length && !lost && !busy) {
    updateStart(scope, { ...blank, folder });
  }
}
