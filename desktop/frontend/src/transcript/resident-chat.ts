// Resident chat store per (connection generation, profile id, conversation id):
// the communication items of the Resident's chat page, merged by key. Reads are
// serialised; a newest-page refresh pages back until it meets a loaded item, so a
// burst missed while disconnected leaves no hole. Past catchUpPages it keeps the
// fresh window alone and older items return through Load earlier.
// A quote jump to an item outside the window reads a detached window around it
// (Load earlier and Load later at its edges); the main window stays and keeps
// refreshing, and the two merge when they meet. Jumps stack per conversation:
// each Back returns one level, the last one to the Chat position before them.
// Every navigation intent (a jump, Back, Latest, a send, leaving Chat) takes a
// new token; a read finishing under an older token writes nothing.

import { signal, type Signal } from "@preact/signals";
import { generation } from "../bridge/events";
import type { ApiError, ChatItem, ChatPage, ReplyMark } from "../bridge/types";
import { Chat, ChatAfter, ChatAround, isStale } from "../bridge/wails";
import { reading, readingKey, sourceJump, type Reading, type Saved } from "./reading";
import { residentView } from "./resident-mode";

export const chatPageRows = 50;
export const catchUpPages = 4;
/** How long a jumped-to item stays highlighted. */
const hitMs = 2000;

/** A window of Chat items read around a quoted original, apart from the main (newest) window. */
export interface ChatWindow {
  /** Oldest first. */
  items: ChatItem[];
  before: string;
  olderMore: boolean;
  after: string;
  newerMore: boolean;
}

/** One quote jump: the window Chat showed (null: the main one) and the position on it before the jump. */
export interface ChatJump {
  window: ChatWindow | null;
  at: Saved;
}

export interface ChatStore {
  readonly generation: number;
  readonly profileId: string;
  readonly conversationId: string;
  /** Oldest first, in the order of the chat route. */
  items: Signal<ChatItem[]>;
  /** Older items exist ("Load earlier"). */
  olderMore: Signal<boolean>;
  loaded: Signal<boolean>;
  error: Signal<string>;
  /** local_reply of the last newest page read; null before one succeeded. */
  localReply: Signal<ReplyMark | null>;
  /** The window shown instead of the main one after a jump; null shows the main window. */
  detached: Signal<ChatWindow | null>;
  /** Quote jumps, oldest first; Back pops one. */
  jumps: Signal<ChatJump[]>;
  /** Key of the item a jump highlights. */
  hit: Signal<string>;
  /** Key a quote pointed to that is no Chat item. */
  notInChat: Signal<string>;
}

interface Internal extends ChatStore {
  /** Cursor of the page before the oldest loaded item. */
  before: string;
  tail: Promise<void>;
  queued: Record<string, boolean>;
  /** Token of the newest navigation intent. */
  nav: number;
  /** The jump waiting for its read: a second tap on its key joins it. */
  jumping: { key: string; done: Promise<void> } | null;
}

let stores = new Map<string, Internal>();
let storesGeneration = -1;

const gone = { code: "gone", message: "chat store of an earlier connection", retryable: false };

function current(s: Internal): boolean {
  return s.generation === generation.value && stores.get(s.profileId + "/" + s.conversationId) === s;
}

/** chatStore returns the store of a Resident conversation for the current generation. */
export function chatStore(profileId: string, conversationId: string): ChatStore {
  if (storesGeneration !== generation.value) {
    stores = new Map();
    storesGeneration = generation.value;
  }
  const key = profileId + "/" + conversationId;
  let s = stores.get(key);
  if (!s) {
    s = {
      generation: storesGeneration,
      profileId,
      conversationId,
      items: signal([]),
      olderMore: signal(false),
      loaded: signal(false),
      error: signal(""),
      localReply: signal(null),
      detached: signal(null),
      jumps: signal([]),
      hit: signal(""),
      notInChat: signal(""),
      before: "",
      tail: Promise.resolve(),
      queued: {},
      nav: 0,
      jumping: null,
    };
    stores.set(key, s);
  }
  return s;
}

async function page(s: Internal, read: Promise<ChatPage>): Promise<ChatPage> {
  const p = await read;
  if (!current(s)) {
    throw gone;
  }
  return p;
}

const before = (s: Internal, cursor: string) => page(s, Chat(s.profileId, s.conversationId, cursor, chatPageRows));

async function newest(s: Internal): Promise<void> {
  const loaded = s.items.value;
  const known = new Set(loaded.map((i) => i.key));
  const pages: ChatItem[][] = [];
  let p: ChatPage;
  let cursor = "";
  let mark: ReplyMark | null = null;
  do {
    p = await before(s, cursor);
    // The newest page's watermark; older pages may read a later one their items do not cover.
    mark ??= p.local_reply;
    pages.unshift(p.items);
    cursor = p.next_before ?? "";
  } while (p.has_more && known.size > 0 && pages.length < catchUpPages && !p.items.some((i) => known.has(i.key)));
  const fresh = pages.flat();
  const keys = new Set(fresh.map((i) => i.key));
  const meet = fresh.find((i) => known.has(i.key));
  const prefix = meet ? loaded.slice(0, loaded.findIndex((i) => i.key === meet.key)).filter((i) => !keys.has(i.key)) : [];
  if (!prefix.length) {
    s.before = cursor;
    s.olderMore.value = p.has_more;
  }
  s.items.value = [...prefix, ...fresh];
  s.localReply.value = mark;
  s.loaded.value = true;
}

async function earlier(s: Internal): Promise<void> {
  if (!s.olderMore.value) {
    return;
  }
  const p = await before(s, s.before);
  const known = new Set(s.items.value.map((i) => i.key));
  s.items.value = [...p.items.filter((i) => !known.has(i.key)), ...s.items.value];
  s.before = p.next_before ?? "";
  s.olderMore.value = p.has_more;
}

/** joined merges a detached window that meets the main window into it and answers null; else the window. */
function joined(s: Internal, w: ChatWindow): ChatWindow | null {
  const main = new Set(s.items.value.map((i) => i.key));
  const meet = w.items.findIndex((i) => main.has(i.key));
  if (meet < 0) {
    return w;
  }
  // The main window reaches the newest item, so everything after the meeting item is in it.
  if (meet > 0) {
    s.items.value = [...w.items.slice(0, meet), ...s.items.value];
    s.before = w.before;
    s.olderMore.value = w.olderMore;
  }
  return null;
}

const windowOf = (p: ChatPage): ChatWindow => ({ items: p.items, before: p.next_before ?? "", olderMore: p.has_more, after: p.next_after ?? "", newerMore: !!p.has_newer });

async function older(s: Internal): Promise<void> {
  const w = s.detached.value;
  if (!w?.olderMore) {
    return;
  }
  const p = await before(s, w.before);
  if (s.detached.value !== w) {
    return;
  }
  const known = new Set(w.items.map((i) => i.key));
  s.detached.value = joined(s, { ...w, items: [...p.items.filter((i) => !known.has(i.key)), ...w.items], before: p.next_before ?? "", olderMore: p.has_more });
}

async function newer(s: Internal): Promise<void> {
  const w = s.detached.value;
  if (!w?.newerMore) {
    return;
  }
  const p = await page(s, ChatAfter(s.profileId, s.conversationId, w.after, chatPageRows));
  if (s.detached.value !== w) {
    return;
  }
  const known = new Set(w.items.map((i) => i.key));
  s.detached.value = joined(s, { ...w, items: [...w.items, ...p.items.filter((i) => !known.has(i.key))], after: p.next_after ?? "", newerMore: !!p.has_newer });
}

function enqueue(s: Internal, kind: string, read: (s: Internal) => Promise<void>): Promise<void> {
  if (s.queued[kind]) {
    return s.tail;
  }
  s.queued[kind] = true;
  s.tail = s.tail.then(async () => {
    // Cleared before the read, so an event during it queues one more refresh.
    delete s.queued[kind];
    try {
      await read(s);
      s.error.value = "";
    } catch (err) {
      if (err !== gone && !isStale(err)) {
        s.error.value = (err as ApiError).message ?? String(err);
      }
    }
  });
  return s.tail;
}

/** refreshChat reads the newest page (and older ones up to the loaded items) and merges it. */
export function refreshChat(store: ChatStore): Promise<void> {
  return enqueue(store as Internal, "newest", newest);
}

/** loadEarlierChat reads one page before the oldest loaded item. */
export function loadEarlierChat(store: ChatStore): Promise<void> {
  return enqueue(store as Internal, "earlier", earlier);
}

/** loadOlderChat reads one page before the detached window. */
export function loadOlderChat(store: ChatStore): Promise<void> {
  return enqueue(store as Internal, "older", older);
}

/** loadNewerChat reads one page after the detached window; it merges into the main window when they meet. */
export function loadNewerChat(store: ChatStore): Promise<void> {
  return enqueue(store as Internal, "newer", newer);
}

/** chatReading is the conversation's scroll state; while jumps are open it saves under a key of its own, so Chat's position stays. */
function chatReading(store: ChatStore): Reading {
  return reading(readingKey(store.profileId, store.conversationId));
}

/** chatViewKey is where Chat's scroll position is saved: the conversation's key, or its jump key while jumps are open. */
export function chatViewKey(store: ChatStore): string {
  const key = readingKey(store.profileId, store.conversationId);
  return store.jumps.value.length ? `${key}#jump` : key;
}

const shownIn = (items: readonly ChatItem[], key: string) => items.some((i) => i.key === key);

/** intent starts a navigation intent: reads of earlier ones write nothing. */
function intent(s: Internal): number {
  s.jumping = null;
  return ++s.nav;
}

/** live reports that the intent of token still owns Chat: no later intent, Chat on screen, no source jump waiting. */
function live(s: Internal, token: number): boolean {
  return current(s) && s.nav === token && residentView(s.profileId, s.conversationId) === "chat" && sourceJump.value !== chatReading(s);
}

/** around reads the window around key: null when key is no Chat item, undefined when the read failed. */
async function around(s: Internal, key: string, token: number): Promise<ChatWindow | null | undefined> {
  let read: ChatWindow | null | undefined;
  await enqueue(s, `around:${token}`, async () => {
    try {
      read = windowOf(await page(s, ChatAround(s.profileId, s.conversationId, key, chatPageRows)));
    } catch (err) {
      if ((err as ApiError).details?.reason !== "not_in_chat") throw err;
      read = null;
    }
  });
  return read;
}

/**
 * jumpChat shows the Chat item with this key: in the window on screen, else in the main window, else in a
 * detached window read around it. An item that is no Chat item leaves the page and shows notInChat.
 */
export function jumpChat(store: ChatStore, key: string): Promise<void> {
  const s = store as Internal;
  if (s.jumping?.key === key) {
    return s.jumping.done;
  }
  const token = intent(s);
  const done = jump(s, key, token).finally(() => {
    if (s.nav === token) s.jumping = null;
  });
  s.jumping = { key, done };
  return done;
}

async function jump(s: Internal, key: string, token: number): Promise<void> {
  s.notInChat.value = "";
  let w = s.detached.value;
  if (!shownIn(w?.items ?? s.items.value, key)) {
    if (shownIn(s.items.value, key)) {
      w = null;
    } else {
      const read = await around(s, key, token);
      if (read === undefined || !live(s, token)) {
        return;
      }
      if (read === null) {
        s.notInChat.value = key;
        return;
      }
      w = joined(s, read);
    }
  }
  const r = chatReading(s);
  const at = r.position();
  s.jumps.value = [...s.jumps.value, { window: s.detached.value, at }];
  if (residentView(s.profileId, s.conversationId) === "chat") r.persistAs(chatViewKey(s));
  s.detached.value = w;
  r.revealKey(key);
  s.hit.value = key;
  setTimeout(() => {
    if (s.hit.value === key) s.hit.value = "";
  }, hitMs);
}

/**
 * chatBack undoes the last jump: its window and position; after the last one Chat is where it was before the
 * jumps. The position applies once its rows render; a main window the refresh replaced meanwhile is read again
 * around the saved row, and the level pops only once that read succeeds.
 */
export function chatBack(store: ChatStore): void {
  const s = store as Internal;
  const last = s.jumps.value.at(-1);
  if (!last) {
    return;
  }
  const token = intent(s);
  s.notInChat.value = "";
  s.hit.value = "";
  const r = chatReading(s);
  const pop = (window: ChatWindow | null) => {
    s.jumps.value = s.jumps.value.slice(0, -1);
    if (residentView(s.profileId, s.conversationId) === "chat") r.persistAs(chatViewKey(s));
    r.restorePosition(last.at);
    s.detached.value = window;
  };
  const { anchorKey, state } = last.at;
  if (last.window || state !== "reading" || !anchorKey || shownIn(s.items.value, anchorKey)) {
    pop(last.window);
    return;
  }
  // The level stays until its window is read: a cancelled or failed read leaves the window and position on screen.
  void around(s, anchorKey, token).then((read) => {
    if (read === undefined || !live(s, token)) return;
    pop(read && joined(s, read));
    if (!read) r.follow();
  });
}

/** leaveChatJumps ends any navigation: drops the jumps and the detached window so the main window shows (a send, the Latest pill); the caller then follows. */
export function leaveChatJumps(store: ChatStore): void {
  const s = store as Internal;
  intent(s);
  s.notInChat.value = "";
  if (!s.jumps.value.length && !s.detached.value) {
    return;
  }
  s.jumps.value = [];
  s.detached.value = null;
  if (residentView(s.profileId, s.conversationId) === "chat") chatReading(s).persistAs(chatViewKey(s));
}

/** cancelChatJump drops a jump still reading when Chat leaves the screen; the jumps made stay. */
export function cancelChatJump(store: ChatStore): void {
  intent(store as Internal);
}
