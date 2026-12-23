// Composer admission logic, free of DOM. One pending record per conversation
// holds the immutable snapshot {requestID, text, mode, attachments, replyTo} that was
// sent. It is written before posting, so a double click or a retry after an
// unknown outcome (also after a reload) re-posts the same payload under the
// same id and the daemon deduplicates it. With a storage, drafts, their reply
// quotes and pending records persist per (profile, conversation) across reloads.

import type { ApiError, InputMode, Receipt } from "../bridge/types";
import type { ReplyTo } from "./reply";

// A "pending" receipt is bound but not yet admitted. The client re-posts the
// same request id, which the daemon admits idempotently, until the receipt
// settles or the attempts run out.
const PENDING_RETRIES = 5;
const PENDING_DELAY_MS = 500;
const STORAGE_PREFIX = "stead.composer.v1";

export type Sleep = (ms: number) => Promise<void>;
/** A message whose text is the goal of the conversation; replaces is the unfinished goal the owner agreed to replace. */
export interface GoalInput {
  readonly replaces?: string;
}
/** epoch is the Resident epoch the input is fenced to, 0 for an ordinary conversation; replyTo is the key of the agent message the input replies to (a Resident Chat key or m:<id>), "" for none. */
export type SubmitFn = (requestID: string, conversationID: string, text: string, mode: InputMode, attachments: readonly string[], epoch: number, replyTo: string, goal?: GoalInput) => Promise<Receipt>;
/** AttachmentsFn returns the attachment ids ready to go with the next input. */
export type AttachmentsFn = (conversationID: string) => string[];
export type LookupFn = (requestID: string) => Promise<Receipt>;

const delay: Sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

export interface Pending {
  readonly requestID: string;
  readonly text: string;
  readonly mode: InputMode;
  readonly attachments: readonly string[];
  /** The Resident epoch the snapshot was sent in; a retry re-posts it unchanged, so it never lands in a later epoch. */
  readonly epoch?: number;
  /** The agent message the input replies to. */
  readonly replyTo?: ReplyTo;
  readonly goal?: GoalInput;
}

/** snapshot is what one request posts; the caller passes a quote only where the conversation carries one. */
function snapshot(requestID: string, text: string, mode: InputMode, attachments: readonly string[], epoch: number, replyTo: ReplyTo | undefined, goal: GoalInput | undefined): Pending {
  return Object.freeze({ requestID, text, mode, attachments: Object.freeze([...attachments]), ...(epoch ? { epoch } : {}), ...(replyTo ? { replyTo } : {}), ...(goal ? { goal } : {}) });
}

export type DraftStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

export interface Composer {
  newID: () => string;
  sleep: Sleep;
  storage: DraftStorage | null;
  profileId: string;
  attachments: AttachmentsFn;
  drafts: Record<string, string>;
  /** The quote of the draft: the agent message it replies to. */
  replies: Record<string, ReplyTo>;
  pending: Record<string, Pending>;
  inFlight: Record<string, boolean>;
  lastSent: Record<string, string>;
  loaded: Record<string, boolean>;
}

export type SendResult = { receipt: Receipt; pending?: true } | { error: ApiError; keep: boolean };

export interface Options {
  storage?: DraftStorage | null;
  profileId?: string;
  attachments?: AttachmentsFn;
}

/** settle runs call() and repeats it while the receipt is pending. */
export async function settle(call: () => Promise<Receipt>, sleep: Sleep = delay): Promise<Receipt> {
  for (let n = 0; ; n++) {
    const receipt = await call();
    if (receipt?.status !== "pending" || n >= PENDING_RETRIES) {
      return receipt;
    }
    await sleep(PENDING_DELAY_MS * (n + 1));
  }
}

export function create(newID: () => string, sleep: Sleep = delay, options: Options = {}): Composer {
  return {
    newID,
    sleep,
    storage: options.storage ?? null,
    profileId: options.profileId ?? "",
    attachments: options.attachments ?? (() => []),
    drafts: {},
    replies: {},
    pending: {},
    inFlight: {},
    lastSent: {},
    loaded: {},
  };
}

function storageKey(c: Composer, conversationID: string): string {
  return `${STORAGE_PREFIX}/${c.profileId}/${conversationID}`;
}

function load(c: Composer, conversationID: string): void {
  if (c.loaded[conversationID]) {
    return;
  }
  c.loaded[conversationID] = true;
  const raw = c.storage?.getItem(storageKey(c, conversationID));
  if (!raw) {
    return;
  }
  const saved = JSON.parse(raw) as { draft?: string; reply?: ReplyTo; pending?: Pending };
  if (saved.draft) {
    c.drafts[conversationID] = saved.draft;
  }
  if (saved.reply) {
    c.replies[conversationID] = saved.reply;
  }
  if (saved.pending) {
    c.pending[conversationID] = Object.freeze(saved.pending);
  }
}

/** save persists the draft and pending snapshot; false when the storage refused the write. */
function save(c: Composer, conversationID: string): boolean {
  if (!c.storage) {
    return true;
  }
  const draft = c.drafts[conversationID] || "";
  const reply = c.replies[conversationID];
  const pending = c.pending[conversationID];
  try {
    if (!draft && !reply && !pending) {
      c.storage.removeItem(storageKey(c, conversationID));
    } else {
      c.storage.setItem(storageKey(c, conversationID), JSON.stringify({ draft, reply, pending }));
    }
    return true;
  } catch {
    return false;
  }
}

/** A request id that could not be saved cannot be retried after a reload, so send and resend never post it and answer "unsaved". */
/** replace makes p the pending snapshot only if it is saved; otherwise before stays pending. */
function replace(c: Composer, conversationID: string, p: Pending, before: Pending | undefined): boolean {
  c.pending[conversationID] = p;
  if (save(c, conversationID)) {
    return true;
  }
  if (before) {
    c.pending[conversationID] = before;
  } else {
    delete c.pending[conversationID];
  }
  return false;
}

export const unsavedText = "Could not save the message before sending. Free up local storage and try again.";

export function setDraft(c: Composer, conversationID: string, text: string): void {
  load(c, conversationID);
  c.drafts[conversationID] = text;
  save(c, conversationID);
}

export function draft(c: Composer, conversationID: string): string {
  load(c, conversationID);
  return c.drafts[conversationID] || "";
}

/** setReply quotes the agent message the draft replies to; null cancels the quote. */
export function setReply(c: Composer, conversationID: string, reply: ReplyTo | null): void {
  load(c, conversationID);
  if (reply) {
    c.replies[conversationID] = reply;
  } else {
    delete c.replies[conversationID];
  }
  save(c, conversationID);
}

export function replyFor(c: Composer, conversationID: string): ReplyTo | undefined {
  load(c, conversationID);
  return c.replies[conversationID];
}

export function busy(c: Composer, conversationID: string): boolean {
  return !!c.inFlight[conversationID];
}

/** pendingFor returns the snapshot whose outcome is not yet known, if any. */
export function pendingFor(c: Composer, conversationID: string): Pending | undefined {
  load(c, conversationID);
  return c.pending[conversationID];
}

export function lastSent(c: Composer, conversationID: string): string {
  return c.lastSent[conversationID] || "";
}

/** dismiss forgets the pending snapshot; the draft stays. */
export function dismiss(c: Composer, conversationID: string): void {
  load(c, conversationID);
  delete c.pending[conversationID];
  save(c, conversationID);
}

/** confirmed forgets the pending snapshot of a request whose history row exists, so the next send gets a fresh id. */
export function confirmed(c: Composer, conversationID: string, requestID: string): void {
  load(c, conversationID);
  if (c.pending[conversationID]?.requestID === requestID) {
    delete c.pending[conversationID];
    save(c, conversationID);
  }
}

/**
 * keepRequestID tells whether a failed command must be retried with the same
 * request id: only when the outcome is unknown. A "rejected" receipt means
 * nothing was admitted, so the next attempt may use a fresh id.
 */
export function keepRequestID(err: ApiError | undefined): boolean {
  return !!(err && err.retryable && !(err.details && err.details.receipt_status === "rejected"));
}

/** typedText is the message as the owner writes it. */
export const typedText = (sent: Pick<Pending, "text" | "goal">) => (sent.goal ? `/goal ${sent.text}` : sent.text);

// finish applies a definitive receipt: the snapshot is resolved, and the draft
// is cleared only when it still holds what was typed at send time.
function finish(c: Composer, conversationID: string, sent: Pending, typed: string | null, receipt: Receipt): void {
  if (c.pending[conversationID] === sent) {
    delete c.pending[conversationID];
  }
  if (receipt?.status !== "rejected") {
    c.lastSent[conversationID] = typedText(sent);
    if (typed !== null && c.drafts[conversationID] === typed) {
      c.drafts[conversationID] = "";
    }
  }
  save(c, conversationID);
}

function post(c: Composer, conversationID: string, sent: Pending, typed: string | null, submit: SubmitFn): Promise<SendResult> {
  c.inFlight[conversationID] = true;
  return settle(() => submit(sent.requestID, conversationID, sent.text, sent.mode, sent.attachments, sent.epoch ?? 0, sent.replyTo?.key ?? "", ...(sent.goal ? [sent.goal] : [])), c.sleep).then(
    (receipt): SendResult => {
      c.inFlight[conversationID] = false;
      if (receipt?.status === "pending") {
        // Still pending after the re-posts: keep the draft and the id.
        return { receipt, pending: true };
      }
      finish(c, conversationID, sent, typed, receipt);
      return { receipt };
    },
    (error: ApiError): SendResult => {
      c.inFlight[conversationID] = false;
      const keep = keepRequestID(error);
      if (!keep && c.pending[conversationID] === sent) {
        delete c.pending[conversationID];
        save(c, conversationID);
      }
      return { error, keep };
    },
  );
}

/**
 * send admits text (default: the current draft) with the ready attachments and the draft's quote.
 * It returns null when nothing was sent (empty text or a request already in
 * flight), else a promise of {receipt}, {receipt, pending: true} or
 * {error, keep}. pending and keep=true mean the outcome is unknown; the id
 * stays for a retry of the same snapshot. An input with attachments is always
 * a follow_up (the daemon refuses steering images). On admission the draft is
 * cleared if it was not edited meanwhile. allowEmpty admits whitespace-only
 * text (the caller has ready attachments). A nonzero epoch fences the input to
 * that Resident epoch. quotes says the conversation carries the draft's quote:
 * the Resident (epoch) or an ordinary conversation whose daemon has input.reply_to.
 * goal makes the text the goal of the conversation.
 */
export function send(c: Composer, conversationID: string, mode: InputMode, submit: SubmitFn, text?: string, allowEmpty = false, epoch = 0, quotes = epoch !== 0, goal?: GoalInput): Promise<SendResult> | "unsaved" | null {
  const typed = draft(c, conversationID);
  const body = text ?? typed;
  if ((!allowEmpty && !body.trim()) || c.inFlight[conversationID]) {
    return null;
  }
  const attachments = c.attachments(conversationID);
  const effective: InputMode = attachments.length ? "follow_up" : mode;
  const reply = quotes ? c.replies[conversationID] : undefined;
  const before = c.pending[conversationID];
  let p = before;
  if (!p || p.text !== body || p.mode !== effective || p.attachments.join("\n") !== attachments.join("\n") || (p.epoch ?? 0) !== epoch || p.replyTo?.key !== reply?.key || !p.goal !== !goal || p.goal?.replaces !== goal?.replaces) {
    p = snapshot(c.newID(), body, effective, attachments, epoch, reply, goal);
    if (!replace(c, conversationID, p, before)) {
      return "unsaved";
    }
  }
  return post(c, conversationID, p, typed, submit);
}

/** retry re-posts the pending snapshot unchanged, whatever the draft holds now. */
export function retry(c: Composer, conversationID: string, submit: SubmitFn): Promise<SendResult> | null {
  const p = pendingFor(c, conversationID);
  if (!p || c.inFlight[conversationID]) {
    return null;
  }
  return post(c, conversationID, p, typedText(p), submit);
}

/** resend posts a copy of a failed snapshot under a fresh request id, in failed.epoch (the current one); the draft is never touched. */
export function resend(c: Composer, conversationID: string, failed: Omit<Pending, "requestID">, submit: SubmitFn): Promise<SendResult> | "unsaved" | null {
  if (c.inFlight[conversationID]) {
    return null;
  }
  load(c, conversationID);
  const p = snapshot(c.newID(), failed.text, failed.mode, failed.attachments, failed.epoch ?? 0, failed.replyTo, failed.goal);
  if (!replace(c, conversationID, p, c.pending[conversationID])) {
    return "unsaved";
  }
  return post(c, conversationID, p, null, submit);
}

/** check asks the daemon for the receipt of the pending snapshot. */
export function check(c: Composer, conversationID: string, lookup: LookupFn): Promise<SendResult> | null {
  const p = pendingFor(c, conversationID);
  if (!p || c.inFlight[conversationID]) {
    return null;
  }
  c.inFlight[conversationID] = true;
  return lookup(p.requestID).then(
    (receipt): SendResult => {
      c.inFlight[conversationID] = false;
      if (receipt?.status === "pending") {
        return { receipt, pending: true };
      }
      finish(c, conversationID, p, typedText(p), receipt);
      return { receipt };
    },
    (error: ApiError): SendResult => {
      c.inFlight[conversationID] = false;
      return { error, keep: true };
    },
  );
}
