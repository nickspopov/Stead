// Board change tracking: board.changed bumps a per-board tick; a shown board
// marks its tick seen, so the conversation's Board button and the board tabs can show a dot.
import { signal } from "@preact/signals";
import type { Envelope } from "../bridge/types";
import { openPanel } from "../panel/state";
import { prefs, setPref } from "../state/prefs";
import { globalScope } from "./api";

const key = (profileId: string, scope: string) => `${profileId}\n${scope}`;

/** ticks counts board.changed events per profile and board scope. */
export const ticks = signal<Record<string, number>>({});
const seen = signal<Record<string, number>>({});

export const boardTick = (profileId: string, scope: string) => ticks.value[key(profileId, scope)] ?? 0;

export function bumpBoardTick(profileId: string, scope: string): void {
  const k = key(profileId, scope);
  ticks.value = { ...ticks.value, [k]: (ticks.value[k] ?? 0) + 1 };
}

export function markSeen(profileId: string, scope: string): void {
  const k = key(profileId, scope);
  if ((seen.value[k] ?? 0) !== (ticks.value[k] ?? 0)) {
    seen.value = { ...seen.value, [k]: ticks.value[k] ?? 0 };
  }
}

/** boardUnseen is true when the board changed since it was last shown. */
export const boardUnseen = (profileId: string, scope: string) => (ticks.value[key(profileId, scope)] ?? 0) > (seen.value[key(profileId, scope)] ?? 0);

/** globalChanges counts board.changed events of global boards per profile, so the board list follows them. */
export const globalChanges = signal<Record<string, number>>({});

/** selectedBoard is the global board shown per profile. */
export const selectedBoard = signal<Record<string, string>>({});

/** phoneBoardOpen is true on a phone when a board is opened over the board list. */
export const phoneBoardOpen = signal(false);

/** boardEnvelope follows board.changed and board-list invalidations. */
export function boardEnvelope(envelope: Envelope): void {
  const event = envelope.event;
  if (!event?.profile_id) {
    return;
  }
  if (event.kind === "snapshot.invalidate") {
    const sections = (event.payload as { sections?: string[] } | undefined)?.sections;
    if (sections?.includes("boards")) {
      globalChanges.value = { ...globalChanges.value, [event.profile_id]: (globalChanges.value[event.profile_id] ?? 0) + 1 };
    }
    return;
  }
  if (event.kind !== "board.changed") {
    return;
  }
  const scope = (event.payload as { scope?: string } | undefined)?.scope ?? "";
  const global = scope === globalScope || scope.startsWith(`${globalScope}:`);
  const k = key(event.profile_id, global ? scope : event.conversation_id || globalScope);
  ticks.value = { ...ticks.value, [k]: (ticks.value[k] ?? 0) + 1 };
  if (global) {
    globalChanges.value = { ...globalChanges.value, [event.profile_id]: (globalChanges.value[event.profile_id] ?? 0) + 1 };
  }
}

/** activationGuard admits a board send only for an owner interaction inside the
 *  board (decided by the caller) and at most one per gapMs. */
export function activationGuard(now: () => number = Date.now, gapMs = 1000) {
  let sent = -Infinity;
  return {
    allow(ownerInBoard: boolean): "" | "no click in the board" | "too fast" {
      const t = now();
      if (!ownerInBoard) {
        return "no click in the board";
      }
      if (t - sent < gapMs) {
        return "too fast";
      }
      sent = t;
      return "";
    },
  };
}

/** A shown board widens the side panel to at least boardPanelWidth (the owner can resize it back). */
export const boardPanelWidth = 480;
export function widenForBoard(): void {
  if (prefs.value.panelWidth < boardPanelWidth) {
    setPref("panelWidth", boardPanelWidth);
  }
}

export const openBoardPanel = (conversationId: string) => openPanel({ kind: "board", conversationId });
