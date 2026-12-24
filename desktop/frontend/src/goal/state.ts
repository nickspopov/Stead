// The owner's actions on a goal, and the words the line and the card use. The
// daemon holds the goal (Conversation.goal); after every action the list is
// read again, so what is shown is always its answer.

import { signal } from "@preact/signals";
import type { ApiError, Conversation, Goal } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { refreshList } from "../shell/data";
import type { ProfileStore } from "../state/profile";

/** The conversation whose goal card is open. */
export const goalCard = signal<{ profileId: string; conversationId: string } | null>(null);

/** The edits of goals that are not saved, by profile and conversation: kept when the card closes or the goal goes. */
export const goalEdits = signal<Readonly<Record<string, { readonly from: Goal; readonly text: string }>>>({});
export const editKey = (store: ProfileStore, conversationId: string) => `${store.profileId}/${conversationId}`;
export function setGoalEdit(key: string, edit: { from: Goal; text: string } | null): void {
  const { [key]: _, ...rest } = goalEdits.value;
  goalEdits.value = edit ? { ...rest, [key]: edit } : rest;
}

/** The host refuses a goal over this (localapi.MaxGoalChars). */
export const maxGoalChars = 8000;

export const goalsOn = (capabilities: readonly string[]) => capabilities.includes("goal");
export const goalsOff = "This Stead cannot set goals yet. Update it, or write the message without /goal.";
export const goalHint = "Sets a goal: the agent keeps working until it is reached.";

export const goalUnread = "Stead cannot read the goal of this conversation now. Its log has the reason.";

/** unfinished is the goal a new one would replace. */
export const unfinished = (c: Conversation): Goal | undefined => (c.goal && c.goal.state !== "reached" ? c.goal : undefined);

export type GoalAct = "pause" | "resume" | "clear" | "close";

/** actOnGoal resolves with "" or with why it did not work. */
export async function actOnGoal(store: ProfileStore, conversationId: string, goal: Goal, act: GoalAct): Promise<string> {
  try {
    await bridge.GoalCommand(store.profileId, bridge.requestID(), conversationId, `goal.${act}`, goal.id);
    return "";
  } catch (err) {
    return bridge.isStale(err) ? "" : goalError(err);
  } finally {
    await refreshList(store);
  }
}

/** editGoal resolves with "" or with why the text was not taken. */
export async function editGoal(store: ProfileStore, conversationId: string, goal: Goal, text: string): Promise<string> {
  try {
    await bridge.GoalEdit(store.profileId, bridge.requestID(), conversationId, goal.id, goal.revision, text);
    return "";
  } catch (err) {
    if (bridge.isStale(err)) return "The connection changed before the text was saved. Save it again.";
    await refreshList(store);
    // An answer that was lost: the text is there already.
    const now = store.conversations.value.find((c) => c.id === conversationId)?.goal;
    return now?.id === goal.id && now.text === text.trim() ? "" : goalError(err);
  } finally {
    await refreshList(store);
  }
}

function goalError(err: unknown): string {
  const e = err as ApiError;
  switch (e.details?.reason) {
    case "goal_changed":
      return "The goal was changed elsewhere meanwhile. This is how it is now.";
    case "goal_budget":
      return "The token budget of this goal is used up.";
  }
  return e.message ?? String(err);
}

const pad = (n: number) => String(n).padStart(2, "0");

/** goalTime is a time in minutes: <1m · 12m · 1h 05m · 2d 03h. */
export function goalTime(ms: number): string {
  const m = Math.floor(Math.max(0, ms) / 60_000);
  if (m < 60) return m ? `${m}m` : "<1m";
  const h = Math.floor(m / 60);
  return h < 24 ? `${h}h ${pad(m % 60)}m` : `${Math.floor(h / 24)}d ${pad(h % 24)}h`;
}

/** elapsedNow is the goal's time at now, undefined when it is not known. */
export const elapsedNow = (g: Goal, now: number) =>
  g.elapsed_ms === undefined ? undefined : g.elapsed_ms + (g.state === "active" || g.state === "idle" ? Math.max(0, now - Date.parse(g.as_of)) : 0);

/** measures is "1h 12m · 18 turns", without what is not known. */
export function measures(g: Goal, now: number): string {
  const ms = elapsedNow(g, now);
  return [ms !== undefined && goalTime(ms), g.turns !== undefined && `${g.turns} ${g.turns === 1 ? "turn" : "turns"}`].filter(Boolean).join(" · ");
}

/** The reason of a paused or idle goal, in the line and as a sentence in the card. */
export const reasons: Record<NonNullable<Goal["reason"]>, { short: string; long: string }> = {
  owner: { short: "by you", long: "You paused it. Resume lets the agent go on." },
  stopped: { short: "stopped by you", long: "You stopped the agent. Resume lets it go on." },
  step_limit: { short: "step limit", long: "The agent reached the step limit of one turn. Resume lets it go on." },
  budget: { short: "token budget", long: "The token budget is used up, or its use is not known, so the agent cannot go on here. Clear the goal, then set it again without a budget." },
  waiting: { short: "for you", long: "The agent ended its turn without reaching the goal. Read its last message; your answer or Resume lets it go on." },
  scheduled: { short: "for its schedule", long: "The agent ended its turn. A schedule, heartbeat or watch of this conversation wakes it; a message or Resume lets it go on now." },
  failed: { short: "last turn failed", long: "The last turn failed. Resume lets the agent try again." },
  interrupted: { short: "interrupted", long: "The last turn was cut off, for example by a restart. Resume lets the agent go on." },
};

export const resumable = (g: Goal) => (g.state === "paused" || g.state === "idle") && g.reason !== "budget";
