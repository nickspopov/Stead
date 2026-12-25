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

/** stateTicks counts quiet board.state updates per board without marking it unseen or reloading the list. */
const stateTicks = signal<Record<string, number>>({});
export const boardStateTick = (profileId: string, scope: string) => stateTicks.value[key(profileId, scope)] ?? 0;

export function markSeen(profileId: string, scope: string, upTo?: number): void {
  const k = key(profileId, scope);
  const target = upTo ?? (ticks.value[k] ?? 0);
  if ((seen.value[k] ?? 0) < target) {
    seen.value = { ...seen.value, [k]: target };
  }
}

/** boardUnseen is true when the board changed since it was last shown. */
export const boardUnseen = (profileId: string, scope: string) => (ticks.value[key(profileId, scope)] ?? 0) > (seen.value[key(profileId, scope)] ?? 0);

/** globalChanges counts global board list refreshes per profile. */
export const globalChanges = signal<Record<string, number>>({});

/** boardRefresh counts quiet refreshes (resync / all-section invalidation) per profile without inventing unseen ticks. */
export const boardRefresh = signal<Record<string, number>>({});

/** boardReconnect counts stream connected events so mounted lists, frames and standalone windows recover missed events. */
export const boardReconnect = signal(0);

export const boardRefreshFor = (profileId: string) => (boardRefresh.value[profileId] ?? 0) + boardReconnect.value;

/** selectedBoard is the global board shown per profile. */
export const selectedBoard = signal<Record<string, string>>({});

/** phoneBoardOpen is true on a phone when a board is opened over the board list; switchProfile resets it. */
export const phoneBoardOpen = signal(false);

/** boardEnvelope follows board.changed, board invalidations, resync and reconnects. */
export function boardEnvelope(envelope: Envelope): void {
  if (envelope.state === "connected") {
    boardReconnect.value += 1;
    return;
  }
  const event = envelope.event;
  if (!event) {
    return;
  }
  if (event.kind === "resync") {
    if (event.profile_id) {
      globalChanges.value = { ...globalChanges.value, [event.profile_id]: (globalChanges.value[event.profile_id] ?? 0) + 1 };
      boardRefresh.value = { ...boardRefresh.value, [event.profile_id]: (boardRefresh.value[event.profile_id] ?? 0) + 1 };
    } else {
      boardReconnect.value += 1;
    }
    return;
  }
  if (!event.profile_id) {
    return;
  }
  if (event.kind === "snapshot.invalidate") {
    const sections = (event.payload as { sections?: string[] } | undefined)?.sections;
    const all = !sections || sections.length === 0;
    if (all || sections.includes("boards")) {
      globalChanges.value = { ...globalChanges.value, [event.profile_id]: (globalChanges.value[event.profile_id] ?? 0) + 1 };
    }
    if (all) {
      boardRefresh.value = { ...boardRefresh.value, [event.profile_id]: (boardRefresh.value[event.profile_id] ?? 0) + 1 };
    }
    return;
  }
  if (event.kind !== "board.changed" && event.kind !== "board.state") {
    return;
  }
  const scope = (event.payload as { scope?: string } | undefined)?.scope ?? "";
  const global = scope === globalScope || scope.startsWith(`${globalScope}:`);
  const k = key(event.profile_id, global ? scope : event.conversation_id || globalScope);
  if (event.kind === "board.state") {
    stateTicks.value = { ...stateTicks.value, [k]: (stateTicks.value[k] ?? 0) + 1 };
    return;
  }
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
