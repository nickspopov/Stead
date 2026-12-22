// Where due reminders sit in the feed, which of them are on screen, and the
// way to one that is not. Cards are drawn from the daemon's reminder records;
// they are not messages, and a closed or snoozed one is simply no longer there.
import { signal } from "@preact/signals";
import type { ComponentChildren } from "preact";
import type { Conversation, Reminder } from "../bridge/types";
import { loadEarlier, transcript } from "../state/transcript";
import { reading, readingKey } from "../transcript/reading";
import { chatStore, leaveChatJumps, loadEarlierChat } from "../transcript/resident-chat";
import { residentView } from "../transcript/resident-mode";

/** A row of the feed with its time (ms); undefined follows the row before it. */
export interface FeedRow {
  at?: number;
  node: ComponentChildren;
}

export const at = (iso: string | undefined) => (iso ? Date.parse(iso) : undefined);

/** startOfDay is the time of a day divider: everything of that day comes after it. */
export const startOfDay = (iso: string) => new Date(iso).setHours(0, 0, 0, 0);

/**
 * interleave puts each reminder before the first row newer than its showing;
 * with none, at the end. One older than every loaded row is the first.
 */
export function interleave(rows: FeedRow[], reminders: readonly Reminder[] | undefined, card: (r: Reminder) => ComponentChildren): ComponentChildren[] {
  const left = [...(reminders ?? [])].sort((a, b) => Date.parse(a.shown_at) - Date.parse(b.shown_at));
  const out: ComponentChildren[] = [];
  for (const row of rows) {
    while (left.length && row.at !== undefined && row.at > Date.parse(left[0].shown_at)) {
      out.push(card(left.shift()!));
    }
    out.push(row.node);
  }
  return [...out, ...left.map(card)];
}

/** Whether each mounted card is on screen, by card key; cards not mounted are absent. */
export const visibleCards = signal<Record<string, boolean>>({});

export const cardKey = (r: Reminder) => `${r.id}/${r.revision}`;

/** onScreen: half of the card shows, or it fills half of the page when it is taller than that. */
export const onScreen = (e: Pick<IntersectionObserverEntry, "intersectionRatio" | "intersectionRect" | "rootBounds">) =>
  e.intersectionRatio >= 0.5 || (!!e.rootBounds && e.intersectionRect.height >= e.rootBounds.height / 2);

/** watchCard keeps visibleCards for one mounted card; returns the stop function. */
export function watchCard(key: string, node: HTMLElement): () => void {
  const set = (on: boolean) => visibleCards.value[key] !== on && (visibleCards.value = { ...visibleCards.value, [key]: on });
  set(true); // until measured, so a card on screen never flashes the button
  const io =
    typeof IntersectionObserver === "function"
      ? new IntersectionObserver((entries) => set(onScreen(entries.at(-1)!)), { root: node.closest("[data-scroll=transcript]"), threshold: Array.from({ length: 21 }, (_, i) => i / 20) })
      : null; // jsdom has none
  io?.observe(node);
  return () => {
    io?.disconnect();
    const { [key]: _, ...rest } = visibleCards.value;
    visibleCards.value = rest;
  };
}

/** The rows the view on screen reads from: the Resident's Chat or the transcript. */
function source(profileId: string, conversation: Conversation) {
  if (conversation.resident && residentView(profileId, conversation.id) === "chat") {
    const chat = chatStore(profileId, conversation.id);
    return {
      loaded: chat.loaded,
      more: () => chat.olderMore.value && !chat.error.value,
      times: () => chat.items.value.map((i) => at(i.created_at)),
      earlier: () => loadEarlierChat(chat),
      leave: () => leaveChatJumps(chat),
      stays: () => residentView(profileId, conversation.id) === "chat" && !chat.jumps.value.length,
    };
  }
  const store = transcript(profileId, conversation.id);
  return {
    loaded: store.loaded,
    more: () => store.olderMore.value && !store.error.value,
    times: () => store.items.value.map((i) => (i.kind === "row" ? at(i.row.created_at) : undefined)),
    earlier: () => loadEarlier(store),
    leave: () => {},
    stays: () => !conversation.resident || residentView(profileId, conversation.id) !== "chat",
  };
}

/** hiddenReminders are the due reminders with no card on screen, oldest showing first; none while the feed loads. */
export function hiddenReminders(profileId: string, conversation: Conversation): Reminder[] {
  if (!conversation.reminders?.length || !source(profileId, conversation).loaded.value) {
    return [];
  }
  return conversation.reminders.filter((r) => !visibleCards.value[cardKey(r)]);
}

/** The card the button went to last in a conversation; the next click goes on from it. */
const last = new Map<string, string>();
let revealing = 0;

const frame = () => new Promise<void>((done) => requestAnimationFrame(() => setTimeout(done)));

/**
 * revealNext scrolls to the oldest card off screen and, clicked again while
 * reading, to the one after it. History is loaded back to the showing first,
 * so pages arriving later do not push the card away. A later click, leaving
 * the page or going back to the latest rows ends a jump still loading.
 */
export async function revealNext(profileId: string, conversation: Conversation): Promise<void> {
  const hidden = hiddenReminders(profileId, conversation);
  if (!hidden.length) return;
  const key = readingKey(profileId, conversation.id);
  const page = reading(key);
  const shown = (r: Reminder) => Date.parse(r.shown_at);
  // By place in the list: reminders found due by one check share their time.
  const all = conversation.reminders!;
  const from = page.mode.value === "reading" ? all.findIndex((x) => cardKey(x) === last.get(key)) : -1;
  const r = hidden.find((x) => all.indexOf(x) > from) ?? hidden[0];
  last.set(key, cardKey(r));
  const ticket = ++revealing;
  const rows = source(profileId, conversation);
  rows.leave();
  page.read();
  const current = () => ticket === revealing && reading(key) === page && page.mode.value === "reading" && rows.stays();
  while (rows.more()) {
    const times = rows.times();
    const oldest = times.find((t) => t !== undefined);
    if (oldest === undefined || oldest <= shown(r)) break;
    await rows.earlier();
    if (!current()) return;
    if (rows.times().length <= times.length) break;
  }
  await frame(); // the loaded rows render first
  const card = [...document.querySelectorAll<HTMLElement>("[data-reminder]")].find((n) => n.dataset.reminder === cardKey(r));
  if (card && current()) page.reveal(card);
}
