// Resident chat store per (connection generation, profile id, conversation id):
// the communication items of the Resident's chat page, merged by key. Reads are
// serialised; a newest-page refresh pages back until it meets a loaded item, so a
// burst missed while disconnected leaves no hole. Past catchUpPages it keeps the
// fresh window alone and older items return through Load earlier.

import { signal, type Signal } from "@preact/signals";
import { generation } from "../bridge/events";
import type { ApiError, ChatItem, ChatPage, ReplyMark } from "../bridge/types";
import { Chat, isStale } from "../bridge/wails";

export const chatPageRows = 50;
export const catchUpPages = 4;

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
}

interface Internal extends ChatStore {
  /** Cursor of the page before the oldest loaded item. */
  before: string;
  tail: Promise<void>;
  queued: { newest: boolean; earlier: boolean };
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
      before: "",
      tail: Promise.resolve(),
      queued: { newest: false, earlier: false },
    };
    stores.set(key, s);
  }
  return s;
}

async function page(s: Internal, before: string): Promise<ChatPage> {
  const p = await Chat(s.profileId, s.conversationId, before, chatPageRows);
  if (!current(s)) {
    throw gone;
  }
  return p;
}

async function newest(s: Internal): Promise<void> {
  const loaded = s.items.value;
  const known = new Set(loaded.map((i) => i.key));
  const pages: ChatItem[][] = [];
  let p: ChatPage;
  let cursor = "";
  let mark: ReplyMark | null = null;
  do {
    p = await page(s, cursor);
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
  const p = await page(s, s.before);
  const known = new Set(s.items.value.map((i) => i.key));
  s.items.value = [...p.items.filter((i) => !known.has(i.key)), ...s.items.value];
  s.before = p.next_before ?? "";
  s.olderMore.value = p.has_more;
}

function enqueue(s: Internal, kind: "newest" | "earlier"): Promise<void> {
  if (s.queued[kind]) {
    return s.tail;
  }
  s.queued[kind] = true;
  s.tail = s.tail.then(async () => {
    // Cleared before the read, so an event during it queues one more refresh.
    s.queued[kind] = false;
    try {
      await (kind === "newest" ? newest(s) : earlier(s));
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
  return enqueue(store as Internal, "newest");
}

/** loadEarlierChat reads one page before the oldest loaded item. */
export function loadEarlierChat(store: ChatStore): Promise<void> {
  return enqueue(store as Internal, "earlier");
}
