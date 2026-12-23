// Composer admission logic, free of DOM. Every message the owner sent has a
// record: the immutable snapshot {requestID, text, mode, attachments, replyTo}
// and its outcome. It is written before posting, so a double click or a retry
// after an unknown outcome (also after a reload) re-posts the same payload under
// the same id and the daemon deduplicates it. It leaves when the message's row is
// in the history, when the daemon says its work is settled, or when the owner
// dismisses or edits it. Drafts, their reply quotes and the records persist per
// (profile, conversation) across reloads. The records are read from the storage
// at each change, never from memory: another tab may have changed them.

import type { ApiError, InputMode, Receipt } from "../bridge/types";
import { settled } from "./outbox";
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

/** Message is a sent message and what is known of it; without a state its outcome is unknown, or it is on its way. */
export interface Message extends Pending {
  readonly state?: "accepted" | "failed";
  /** The admitted work of an accepted message. */
  readonly workID?: string;
  /** Why a failed one was refused. */
  readonly error?: string;
}

/** Saved is the storage entry. pending is the newest message that the daemon has not accepted: all that a page of a release before sent reads and writes. */
interface Saved {
  draft?: string;
  reply?: ReplyTo;
  pending?: Pending;
  sent?: readonly Message[];
}

/** snapshot is what one request posts; the caller passes a quote only where the conversation carries one. */
function snapshot(requestID: string, text: string, mode: InputMode, attachments: readonly string[], epoch: number, replyTo: ReplyTo | undefined, goal: GoalInput | undefined): Pending {
  return Object.freeze({ requestID, text, mode, attachments: Object.freeze([...attachments]), ...(epoch ? { epoch } : {}), ...(replyTo ? { replyTo } : {}), ...(goal ? { goal } : {}) });
}

export type DraftStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

export interface Composer {
  newID: () => string;
  sleep: Sleep;
  storage: DraftStorage;
  profileId: string;
  attachments: AttachmentsFn;
  drafts: Record<string, string>;
  /** The quote of the draft: the agent message it replies to. */
  replies: Record<string, ReplyTo>;
  /** The message being posted or looked up. */
  inFlight: Record<string, Pending | undefined>;
  lastSent: Record<string, string>;
  loaded: Record<string, boolean>;
}

export type SendResult = { receipt: Receipt; pending?: true } | { error: ApiError; keep: boolean };

/** Why nothing was posted: "unsaved", the storage refused the record; "gone", the message has no record any more, another tab has dealt with it; null, there is no text or another request is in flight. */
export type NotPosted = "unsaved" | "gone" | null;

export interface Options {
  storage?: DraftStorage;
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

function memoryStorage(): DraftStorage {
  const entries = new Map<string, string>();
  return { getItem: (key) => entries.get(key) ?? null, setItem: (key, value) => void entries.set(key, value), removeItem: (key) => void entries.delete(key) };
}

export function create(newID: () => string, sleep: Sleep = delay, options: Options = {}): Composer {
  return {
    newID,
    sleep,
    storage: options.storage ?? memoryStorage(),
    profileId: options.profileId ?? "",
    attachments: options.attachments ?? (() => []),
    drafts: {},
    replies: {},
    inFlight: {},
    lastSent: {},
    loaded: {},
  };
}

type Place = Pick<Composer, "storage" | "profileId">;
type Change = (sent: readonly Message[]) => readonly Message[];

function storageKey(c: Place, conversationID: string): string {
  return `${STORAGE_PREFIX}/${c.profileId}/${conversationID}`;
}

function read(c: Place, conversationID: string): Saved {
  const raw = c.storage.getItem(storageKey(c, conversationID));
  return raw ? (JSON.parse(raw) as Saved) : {};
}

/** listed is every message of the entry, oldest first; a page of an earlier release leaves only pending. */
function listed({ pending, sent = [] }: Saved): readonly Message[] {
  return pending && !sent.some((m) => m.requestID === pending.requestID) ? [...sent, pending] : sent;
}

/** write returns false when the storage refused the entry; the old one is then still there. */
function write(c: Place, conversationID: string, draft: string, reply: ReplyTo | undefined, sent: readonly Message[]): boolean {
  try {
    if (!draft && !reply && !sent.length) {
      c.storage.removeItem(storageKey(c, conversationID));
    } else {
      const { state, workID, error, ...pending }: Partial<Message> = sent.filter((m) => m.state !== "accepted").at(-1) ?? {};
      c.storage.setItem(storageKey(c, conversationID), JSON.stringify({ draft, reply, pending: pending.requestID ? pending : undefined, sent: sent.length ? sent : undefined }));
    }
    return true;
  } catch {
    return false;
  }
}

function load(c: Composer, conversationID: string): void {
  if (c.loaded[conversationID]) {
    return;
  }
  c.loaded[conversationID] = true;
  const saved = read(c, conversationID);
  if (saved.draft) {
    c.drafts[conversationID] = saved.draft;
  }
  if (saved.reply) {
    c.replies[conversationID] = saved.reply;
  }
}

/** record changes the messages and leaves the stored draft alone: it may be one that another tab is writing. */
function record(c: Place, conversationID: string, change: Change): boolean {
  const saved = read(c, conversationID);
  return write(c, conversationID, saved.draft || "", saved.reply, change(listed(saved)));
}

/** save persists the draft and quote of this tab, in one write with a change of the messages; false when the storage refused it. */
function save(c: Composer, conversationID: string, change: Change = (sent) => sent): boolean {
  load(c, conversationID);
  return write(c, conversationID, c.drafts[conversationID] || "", c.replies[conversationID], change(listed(read(c, conversationID))));
}

const without = (requestID: string) => (sent: readonly Message[]) => sent.filter((m) => m.requestID !== requestID);

export const unsavedText = "Could not save the message before sending. Free up local storage and try again.";
export const busyText = "Another message is on its way. Try again in a moment.";
export const goneText = "This message is no longer open here. Nothing was sent.";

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

/** messages returns the sent messages that are not settled, oldest first. */
export function messages(c: Composer, conversationID: string): readonly Message[] {
  return listed(read(c, conversationID));
}

/** pendingFor returns the newest message if its outcome is not yet known. */
export function pendingFor(c: Composer, conversationID: string): Pending | undefined {
  const newest = messages(c, conversationID).at(-1);
  return newest?.state ? undefined : newest;
}

export function lastSent(c: Composer, conversationID: string): string {
  return c.lastSent[conversationID] || "";
}

/** dismiss forgets a message; the draft stays. */
export function dismiss(c: Composer, conversationID: string, requestID: string): void {
  if (messages(c, conversationID).some((m) => m.requestID === requestID)) {
    record(c, conversationID, without(requestID));
  }
}

/** takeBack makes a message the draft again, in one write; while the storage refuses it, the message keeps its record. */
export function takeBack(c: Composer, conversationID: string, requestID: string, text: string, reply: ReplyTo | undefined): void {
  load(c, conversationID);
  c.drafts[conversationID] = text;
  if (reply) {
    c.replies[conversationID] = reply;
  } else {
    delete c.replies[conversationID];
  }
  save(c, conversationID, without(requestID));
}

/** forgotten makes an accepted message one of unknown outcome again: the daemon does not know it any more, for example after a restored backup. */
export function forgotten(c: Composer, conversationID: string, requestID: string): void {
  record(c, conversationID, (sent) => sent.map((m) => (m.requestID === requestID ? { ...m, state: undefined, workID: undefined } : m)));
}

/** vacant tells whether a message can become the draft: neither this tab nor the storage, where another tab writes, holds one. */
export function vacant(c: Composer, conversationID: string): boolean {
  const saved = read(c, conversationID);
  return !draft(c, conversationID).trim() && !replyFor(c, conversationID) && !saved.draft?.trim() && !saved.reply;
}

/** keep records a message that was sent without a Composer, by the start screen; false when the storage refused it. */
export function keep(c: Place, conversationID: string, message: Message): boolean {
  return record(c, conversationID, (sent) => [...without(message.requestID)(sent), message]);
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

// after is what a definitive receipt leaves of a record: nothing when the work
// is settled, or when there is no work whose end could be followed. A refusal
// that comes late never takes back an acceptance: the same request can be posted
// from two tabs, refused for one and then admitted for the other.
function after(m: Message, receipt: Receipt): Message[] {
  if (receipt?.status === "rejected") {
    return [refused(m, receipt.detail || "rejected")];
  }
  return receipt?.status === "accepted" && receipt.work_id && !settled(receipt.work_status) ? [{ ...m, state: "accepted", workID: receipt.work_id, error: undefined }] : [];
}

const refused = (m: Message, error: string): Message => (m.state === "accepted" ? m : { ...m, state: "failed", error });

// finish applies a definitive receipt. A record that is gone meanwhile stays gone.
function finish(c: Composer, conversationID: string, sent: Pending, receipt: Receipt): void {
  if (receipt?.status !== "rejected") {
    c.lastSent[conversationID] = typedText(sent);
  }
  record(c, conversationID, (list) => list.flatMap((m) => (m.requestID === sent.requestID ? after(m, receipt) : [m])));
}

function post(c: Composer, conversationID: string, sent: Pending, submit: SubmitFn): Promise<SendResult> {
  c.inFlight[conversationID] = sent;
  return settle(() => submit(sent.requestID, conversationID, sent.text, sent.mode, sent.attachments, sent.epoch ?? 0, sent.replyTo?.key ?? "", ...(sent.goal ? [sent.goal] : [])), c.sleep).then(
    (receipt): SendResult => {
      c.inFlight[conversationID] = undefined;
      if (receipt?.status === "pending") {
        // Still pending after the re-posts: the outcome stays unknown.
        return { receipt, pending: true };
      }
      finish(c, conversationID, sent, receipt);
      return { receipt };
    },
    (error: ApiError): SendResult => {
      c.inFlight[conversationID] = undefined;
      const keep = keepRequestID(error);
      if (!keep) {
        record(c, conversationID, (list) => list.map((m) => (m.requestID === sent.requestID ? refused(m, error.message) : m)));
      }
      return { error, keep };
    },
  );
}

/**
 * send admits text (default: the current draft) with the ready attachments and the draft's quote.
 * It returns why nothing was sent, else a promise of {receipt}, {receipt, pending: true} or
 * {error, keep}. pending and keep=true mean the outcome is unknown; the id
 * stays for a retry of the same snapshot. An input with attachments is always
 * a follow_up (the daemon refuses steering images). The draft
 * and its quote become the message in one write; what is typed later is another one. allowEmpty admits whitespace-only
 * text (the caller has ready attachments). A nonzero epoch fences the input to
 * that Resident epoch. quotes says the conversation carries the draft's quote:
 * the Resident (epoch) or an ordinary conversation whose daemon has input.reply_to.
 * goal makes the text the goal of the conversation.
 */
export function send(c: Composer, conversationID: string, mode: InputMode, submit: SubmitFn, text?: string, allowEmpty = false, epoch = 0, quotes = epoch !== 0, goal?: GoalInput): Promise<SendResult> | NotPosted {
  const body = text ?? draft(c, conversationID);
  if ((!allowEmpty && !body.trim()) || c.inFlight[conversationID]) {
    return null;
  }
  const attachments = c.attachments(conversationID);
  const effective: InputMode = attachments.length ? "follow_up" : mode;
  const reply = quotes ? c.replies[conversationID] : undefined;
  const newest = pendingFor(c, conversationID);
  const same = newest && newest.text === body && newest.mode === effective && newest.attachments.join("\n") === attachments.join("\n") && (newest.epoch ?? 0) === epoch && newest.replyTo?.key === reply?.key && !newest.goal === !goal && newest.goal?.replaces === goal?.replaces;
  const p = same ? newest : snapshot(c.newID(), body, effective, attachments, epoch, reply, goal);
  if (!write(c, conversationID, "", undefined, same ? messages(c, conversationID) : [...messages(c, conversationID), p])) {
    return "unsaved";
  }
  delete c.drafts[conversationID];
  delete c.replies[conversationID];
  return post(c, conversationID, p, submit);
}

/**
 * retry posts a message of unknown outcome or a refused one again, unchanged and
 * under its request id: the daemon admits that id once, whatever this page, another
 * tab or a page of an earlier release did with it. Only a message refused in an
 * earlier Resident epoch, which can never be admitted there, gets a fresh id in
 * epoch (the current one). The draft is never touched.
 */
export function retry(c: Composer, conversationID: string, requestID: string, epoch: number, submit: SubmitFn): Promise<SendResult> | NotPosted {
  if (c.inFlight[conversationID]) {
    return null;
  }
  const known = messages(c, conversationID).find((m) => m.requestID === requestID);
  if (!known) {
    return "gone";
  }
  if (known.state !== "failed") {
    return post(c, conversationID, known, submit);
  }
  const moved = (known.epoch ?? 0) !== epoch;
  const p = snapshot(moved ? c.newID() : requestID, known.text, known.mode, known.attachments, epoch, known.replyTo, known.goal);
  if (!record(c, conversationID, (sent) => sent.map((m) => (m.requestID === requestID ? p : m)))) {
    return "unsaved";
  }
  return post(c, conversationID, p, submit);
}

/** check asks the daemon for the receipt of a message. */
export function check(c: Composer, conversationID: string, p: Pending, lookup: LookupFn): Promise<SendResult> | null {
  if (c.inFlight[conversationID]) {
    return null;
  }
  c.inFlight[conversationID] = p;
  return lookup(p.requestID).then(
    (receipt): SendResult => {
      c.inFlight[conversationID] = undefined;
      if (receipt?.status === "pending") {
        return { receipt, pending: true };
      }
      finish(c, conversationID, p, receipt);
      return { receipt };
    },
    (error: ApiError): SendResult => {
      c.inFlight[conversationID] = undefined;
      return { error, keep: true };
    },
  );
}
