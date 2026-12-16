// Attention (spec §3.5): client state, no daemon store. Each (profile,
// conversation) keeps a last-seen watermark {messageId, runId} in localStorage
// next to what the client last learned about it; attention is the difference.
// A Resident conversation is quiet by design: only its local-audience replies
// raise unread, failures stay separate, and nothing else lights it.

import { signal } from "@preact/signals";
import type { ApiEvent, Conversation, RunStatus } from "../bridge/types";
import { readLocal, writeLocal } from "./storage";

export type AttentionKind = "failed" | "finished" | "unread";

interface Entry {
  seen: { messageId: number; runId: string };
  known: { messageId: number; runId: string; status: string };
  /** The run present when the conversation was first observed; it never raises attention. */
  quiet: string;
  /** Unseen child results and job failures, one key each. */
  marks: string[];
  /** Set from the conversation list; absent for ordinary conversations. */
  resident?: boolean;
  /** Local-audience Resident replies: what is known and what the chat rendered. */
  reply?: { known: ReplyMark; seen: ReplyMark };
}

/** A Resident reply position; each component is its own watermark. */
export interface ReplyMark {
  message_id: number;
  action_seq: number;
}

type State = Record<string, Record<string, Entry>>;

export interface Foreground {
  profileId: string;
  conversationId: string;
}

export const attentionKey = "stead.attention.v1";

const failedStatuses = new Set<string>(["failed", "interrupted"] satisfies RunStatus[]);
const finishedStatuses = new Set<string>(["completed", "cancelled"] satisfies RunStatus[]);
const childResults = new Set(["completed", "failed", "cancelled", "interrupted"]);

function load(): State {
  try {
    return JSON.parse(readLocal(attentionKey) || "{}");
  } catch {
    return {};
  }
}

export const attentionState = signal<State>(load());

function blank(): Entry {
  return { seen: { messageId: 0, runId: "" }, known: { messageId: 0, runId: "", status: "" }, quiet: "", marks: [] };
}

const zero = (): ReplyMark => ({ message_id: 0, action_seq: 0 });

function raise(to: ReplyMark, mark: Partial<ReplyMark>): void {
  to.message_id = Math.max(to.message_id, Number(mark.message_id ?? 0));
  to.action_seq = Math.max(to.action_seq, Number(mark.action_seq ?? 0));
}

function update(profileId: string, conversationId: string, change: (e: Entry) => void, init: () => Entry = blank): void {
  const state = attentionState.value;
  const profile = state[profileId] ?? {};
  const entry: Entry = structuredClone(profile[conversationId] ?? init());
  change(entry);
  if (JSON.stringify(entry) === JSON.stringify(profile[conversationId])) {
    return;
  }
  attentionState.value = { ...state, [profileId]: { ...profile, [conversationId]: entry } };
  writeLocal(attentionKey, JSON.stringify(attentionState.value));
}

/**
 * observe records conversation list state (fetch, refresh, reconnect). A
 * conversation seen for the first time is a baseline: its current run is quiet,
 * so a first launch does not light up every past run.
 */
export function observe(profileId: string, conversations: Conversation[]): void {
  for (const c of conversations) {
    const run = c.last_run;
    update(
      profileId,
      c.id,
      (e) => {
        if (run) {
          e.known.runId = run.id;
          e.known.status = run.status;
        }
        const resident = c.resident;
        if (!resident) {
          delete e.resident;
          return;
        }
        const listed = resident.local_reply;
        const reply = (e.reply ??= { known: zero(), seen: zero() });
        if (!e.resident) {
          // First sight as a Resident: listed replies are history, except what events already raised.
          if (reply.known.message_id === 0) reply.seen.message_id = listed.message_id;
          if (reply.known.action_seq === 0) reply.seen.action_seq = listed.action_seq;
          e.resident = true;
        }
        raise(reply.known, listed);
      },
      () => ({ ...blank(), quiet: run?.id ?? "", seen: { messageId: 0, runId: run?.id ?? "" } }),
    );
  }
}

/**
 * ingest applies one daemon event of any profile. Events of the foreground
 * conversation advance its watermark at once: they are on screen.
 */
export function ingest(event: ApiEvent, foreground: Foreground | null): void {
  const profileId = event.profile_id;
  const conversationId = event.conversation_id;
  if (!profileId || !conversationId) {
    return;
  }
  const front = foreground?.profileId === profileId && foreground.conversationId === conversationId;
  const payload = (event.payload ?? {}) as Record<string, unknown>;
  switch (event.kind) {
    case "run.started":
    case "run.finished": {
      const runId = String(payload.run_id ?? "");
      const status = event.kind === "run.started" ? "running" : String(payload.status ?? "");
      update(profileId, conversationId, (e) => {
        e.known.runId = runId;
        e.known.status = status;
        if (front) {
          e.seen.runId = runId;
        }
      });
      break;
    }
    case "message.appended": {
      const id = Number(payload.id ?? 0);
      update(profileId, conversationId, (e) => {
        e.known.messageId = Math.max(e.known.messageId, id);
        if (front) {
          e.seen.messageId = e.known.messageId;
        }
      });
      break;
    }
    case "child.changed":
      if (!front && childResults.has(String(payload.status))) {
        mark(profileId, conversationId, `child:${payload.child_id}:${payload.status}`);
      }
      break;
    case "resident.reply":
      if (payload.audience === "local") {
        update(profileId, conversationId, (e) => {
          raise((e.reply ??= { known: zero(), seen: zero() }).known, payload as Partial<ReplyMark>);
        });
      }
      break;
    case "job.occurred":
      if (!front && payload.status === "failed") {
        mark(profileId, conversationId, `job:${payload.occurrence_id ?? payload.job_id}`);
      }
      break;
  }
}

function mark(profileId: string, conversationId: string, key: string): void {
  update(profileId, conversationId, (e) => {
    if (!e.marks.includes(key)) {
      e.marks.push(key);
    }
  });
}

/**
 * seen advances the watermark when a foreground conversation rendered its rows.
 * It clears unread output, finished-while-away and marks; a failed or
 * interrupted run stays flagged until a newer run starts.
 */
export function seen(profileId: string, conversationId: string, messageId: number, runId: string): void {
  update(profileId, conversationId, (e) => {
    e.known.messageId = Math.max(e.known.messageId, messageId);
    e.seen.messageId = e.known.messageId;
    if (runId) {
      e.seen.runId = runId;
    }
    e.marks = [];
  });
}

/**
 * seenResident advances the Resident reply watermark to the newest local reply
 * the chat view rendered. Raw activity never clears it.
 */
export function seenResident(profileId: string, conversationId: string, mark: ReplyMark): void {
  update(profileId, conversationId, (e) => {
    const reply = (e.reply ??= { known: zero(), seen: zero() });
    raise(reply.known, mark);
    raise(reply.seen, mark);
  });
}

/** attention returns the strongest kind for one conversation, or null. */
export function attention(profileId: string, conversationId: string): AttentionKind | null {
  const e = attentionState.value[profileId]?.[conversationId];
  if (!e) {
    return null;
  }
  const fresh = e.known.runId !== "" && e.known.runId !== e.quiet;
  if (fresh && failedStatuses.has(e.known.status)) {
    return "failed";
  }
  if (e.resident) {
    if (e.marks.some((m) => m.startsWith("job:"))) {
      return "failed";
    }
    const r = e.reply;
    return r && (r.known.message_id > r.seen.message_id || r.known.action_seq > r.seen.action_seq) ? "unread" : null;
  }
  if (fresh && finishedStatuses.has(e.known.status) && e.known.runId !== e.seen.runId) {
    return "finished";
  }
  if (e.known.messageId > e.seen.messageId || e.marks.length > 0) {
    return "unread";
  }
  return null;
}

/**
 * profileAttention counts the conversations of a profile that need attention.
 * Events also create entries for subagent conversations, which no list shows,
 * so the active profile passes its listed ids; another profile's list is not
 * loaded and falls back to every stored entry.
 */
export function profileAttention(profileId: string, ids?: readonly string[]): { total: number; failed: number } {
  let total = 0;
  let failed = 0;
  for (const id of ids ?? Object.keys(attentionState.value[profileId] ?? {})) {
    const kind = attention(profileId, id);
    if (kind) {
      total++;
      failed += kind === "failed" ? 1 : 0;
    }
  }
  return { total, failed };
}
