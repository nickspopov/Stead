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

/** watchCard keeps visibleCards for one mounted card; returns the stop function. */
export function watchCard(key: string, node: HTMLElement): () => void {
  const set = (on: boolean) => visibleCards.value[key] !== on && (visibleCards.value = { ...visibleCards.value, [key]: on });
  set(true); // until measured, so a card on screen never flashes the button
  const io =
    typeof IntersectionObserver === "function"
      ? new IntersectionObserver((entries) => set(entries.at(-1)!.intersectionRatio >= 0.5), { root: node.closest("[data-scroll=transcript]"), threshold: [0, 0.5, 1] })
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
    };
  }
  const store = transcript(profileId, conversation.id);
  return {
    loaded: store.loaded,
    more: () => store.olderMore.value && !store.error.value,
    times: () => store.items.value.map((i) => (i.kind === "row" ? at(i.row.created_at) : undefined)),
    earlier: () => loadEarlier(store),
    leave: () => {},
  };
}

/** hiddenReminders are the due reminders with no card on screen, oldest showing first; none while the feed loads. */
export function hiddenReminders(profileId: string, conversation: Conversation): Reminder[] {
  if (!conversation.reminders?.length || !source(profileId, conversation).loaded.value) {
    return [];
  }
  return conversation.reminders.filter((r) => !visibleCards.value[cardKey(r)]);
}

/**
 * revealReminder scrolls to a card. It first loads history back to the
 * showing, so the card is at its place and pages arriving later do not push
 * it away.
 */
export async function revealReminder(profileId: string, conversation: Conversation, r: Reminder): Promise<void> {
  const page = reading(readingKey(profileId, conversation.id));
  const rows = source(profileId, conversation);
  rows.leave();
  page.read();
  const shown = Date.parse(r.shown_at);
  while (rows.more()) {
    const times = rows.times();
    const oldest = times.find((t) => t !== undefined);
    if (oldest === undefined || oldest <= shown) break;
    await rows.earlier();
    if (rows.times().length <= times.length) break;
  }
  page.revealCard(cardKey(r));
}
