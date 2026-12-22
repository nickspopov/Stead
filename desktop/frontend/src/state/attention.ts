// Attention: which conversations need the owner. The host decides what is
// unseen (Conversation.attention), for all devices alike; this module shows it
// and reports what the page has shown. It stores nothing: `shown` keeps, while
// the page lives, the newest positions it put before the owner. They cover the
// listed ones until the host has the report, so nothing flashes on arrival and
// what was read offline is reported on return. A position never covers a newer one.
// A due reminder is separate: the host lists it until the owner answers it, so
// seeing does not clear it and Background does not hide it.

import { effect, signal } from "@preact/signals";
import * as bridge from "../bridge/wails";
import type { Attention, Conversation, SeenReport } from "../bridge/types";
import { connection, profileStore } from "./profile";
import { removeLocal } from "./storage";

export type AttentionKind = "reminder" | "failed" | "unread";

interface Shown {
  generation: number;
  profileId: string;
  conversationId: string;
  seen: SeenReport;
}

/** Answers that will not change: the conversation is gone or not a root, or the connection is another one. */
const refusals = new Set(["not_found", "read_only", "invalid_request", "unsupported", bridge.staleGeneration]);

/** How long a report that failed on the way waits before it is sent again. */
const retryMs = 3000;

/** What this page has shown, by connection generation, profile and conversation. */
const shown = signal<Record<string, Shown>>({});

const keyOf = (generation: number, profileId: string, conversationId: string) => `${generation}/${profileId}/${conversationId}`;

/**
 * markShown records that the page put these positions before the owner: the
 * newest transcript row or Resident Chat reply, an ended run, a failed job.
 * Callers do so only while the owner can be looking (shell/state attentive).
 */
export function markShown(profileId: string, conversationId: string, seen: SeenReport): void {
  const generation = profileStore(profileId).generation;
  const key = keyOf(generation, profileId, conversationId);
  const had = shown.peek()[key]?.seen ?? {};
  const next: SeenReport = {
    message_id: Math.max(had.message_id ?? 0, seen.message_id ?? 0),
    action_seq: Math.max(had.action_seq ?? 0, seen.action_seq ?? 0),
    run_id: seen.run_id || had.run_id,
    failed_job: Math.max(had.failed_job ?? 0, seen.failed_job ?? 0),
  };
  if (next.message_id !== (had.message_id ?? 0) || next.action_seq !== (had.action_seq ?? 0) || next.run_id !== had.run_id || next.failed_job !== (had.failed_job ?? 0)) {
    const current = Object.entries(shown.peek()).filter(([, s]) => s.generation === generation);
    shown.value = { ...Object.fromEntries(current), [key]: { generation, profileId, conversationId, seen: next } };
  }
}

/** news is the part of what the page has shown that concerns something the host lists as unseen. */
function news(listed: Attention, seen: SeenReport): SeenReport {
  return {
    ...(listed.reply?.message_id && seen.message_id ? { message_id: seen.message_id } : {}),
    ...(listed.reply?.action_seq && seen.action_seq ? { action_seq: seen.action_seq } : {}),
    ...(listed.failed_run && seen.run_id ? { run_id: seen.run_id } : {}),
    ...(listed.failed_job && seen.failed_job ? { failed_job: seen.failed_job } : {}),
  };
}

/**
 * reportSeen keeps the host told while the page lives. A report repeats until
 * the host has it or refuses it for good; one still under way when the
 * connection breaks is sent again on return.
 */
export function reportSeen(): () => void {
  removeLocal("stead.attention.v1"); // the marks each page kept before the host did
  const sent = new Map<string, string>();
  const again = signal(0);
  return effect(() => {
    again.value;
    if (connection.value !== "connected") {
      sent.clear();
      return;
    }
    for (const [key, { generation, profileId, conversationId, seen }] of Object.entries(shown.value)) {
      const store = profileStore(profileId);
      const listed = store.generation === generation && store.conversations.value.find((c) => c.id === conversationId)?.attention;
      const report = listed ? news(listed, seen) : {};
      const body = JSON.stringify(report);
      if (body === "{}" || sent.get(key) === body) {
        continue;
      }
      sent.set(key, body);
      bridge.Seen(profileId, conversationId, report).catch((err: { code?: string }) => {
        if (!refusals.has(err.code ?? "") && sent.get(key) === body) {
          sent.delete(key);
          setTimeout(() => again.value++, retryMs);
        }
      });
    }
  });
}

/** attention returns the strongest kind for one conversation, or null. */
export function attention(profileId: string, conversationId: string): AttentionKind | null {
  const listed = profileStore(profileId).conversations.value.find((c) => c.id === conversationId);
  return listed?.reminders?.length ? "reminder" : unseen(profileId, conversationId);
}

/** unseen is the attention that opening the conversation clears: everything but a due reminder. */
export function unseen(profileId: string, conversationId: string): Exclude<AttentionKind, "reminder"> | null {
  const store = profileStore(profileId);
  const listed = store.conversations.value.find((c) => c.id === conversationId)?.attention;
  if (!listed) {
    return null;
  }
  const seen = shown.value[keyOf(store.generation, profileId, conversationId)]?.seen ?? {};
  if ((listed.failed_run && listed.failed_run !== seen.run_id) || (listed.failed_job ?? 0) > (seen.failed_job ?? 0)) {
    return "failed";
  }
  const reply = listed.reply;
  return reply && (reply.message_id > (seen.message_id ?? 0) || reply.action_seq > (seen.action_seq ?? 0)) ? "unread" : null;
}

/** failureOf names what failed in a conversation marked failed: its run, or only a scheduled job. */
export const failureOf = (c: Conversation): "run" | "job" => (c.attention?.failed_run ? "run" : "job");

/** readFrom is the message after which a conversation with something unseen opens, else 0. */
export function readFrom(profileId: string, c: Conversation): number {
  return unseen(profileId, c.id) ? (c.attention?.read_from ?? 0) : 0;
}

export interface AttentionRow {
  conversation: Conversation;
  kind: AttentionKind;
}

/** attentionRows lists the conversations of a profile that need the owner, newest first. A profile whose list is not loaded has none. */
export function attentionRows(profileId: string): AttentionRow[] {
  const rows: AttentionRow[] = [];
  for (const conversation of profileStore(profileId).conversations.value) {
    const kind = attention(profileId, conversation.id);
    if (kind) {
      rows.push({ conversation, kind });
    }
  }
  const at = (r: AttentionRow) => Date.parse(r.conversation.last_activity_at ?? "") || 0;
  return rows.sort((a, b) => at(b) - at(a));
}

/** profileAttention counts the conversations of a profile that need the owner: the tile, its dot and the agent menu. */
export function profileAttention(profileId: string): number {
  return attentionRows(profileId).length;
}
