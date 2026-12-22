// Attention (spec §3.5): client state, no daemon store. Each (profile,
// conversation) keeps a last-seen watermark {messageId, runId} in localStorage
// next to what the client last learned about it; attention is the difference
// in runs and marks, and the message id is where reading resumes.
// A Resident conversation is quiet by design: only its local-audience replies
// raise unread, failures stay separate, and nothing else lights it. An
// ordinary conversation is unread only when a run answered in its local chat
// (run.finished notice "reply"); raw messages and child results are not. Seeing a
// conversation clears its attention, a failed run included; the run keeps its
// outcome in the conversation itself.
// A due reminder is the exception to all of it: the daemon lists it until the
// owner answers it, so seeing does not clear it and Background does not hide it.

import { signal } from "@preact/signals";
import type { ApiEvent, Conversation, RunStatus } from "../bridge/types";
import { profileStore } from "./profile";
import { readLocal, writeLocal } from "./storage";

export type AttentionKind = "reminder" | "failed" | "finished" | "unread";

interface Entry {
  seen: { messageId: number; runId: string };
  known: { messageId: number; runId: string; status: string };
  /** The run present when the conversation was first observed; it never raises attention. */
  quiet: string;
  /** Unseen failed jobs (job:<occurrence>) and runs that replied in the local chat (reply:<run>). */
  marks: string[];
  /** Server event time (Unix ms) per mark for reconciling against background_cleared_at. */
  markAt?: Record<string, number>;
  /** Set from the conversation list; absent for ordinary conversations. */
  resident?: boolean;
  /** Set when the conversation is opted into Background; suppresses all attention. */
  background?: boolean;
  /** The conversation has due reminders, as last listed by the daemon. */
  reminder?: boolean;
  /** Last observed server opt-out cutoff (Unix ms) to prevent resurrecting Background-era runs. */
  clearedAt?: number;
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
const terminalStatuses = new Set([...failedStatuses, ...finishedStatuses]);
/** A run that has ended: only its outcome can be seen. */
const ended = (run: { status: string } | undefined) => !!run && terminalStatuses.has(run.status);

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

function clearEntry(e: Entry): void {
  if (ended(e.known)) {
    e.seen.runId = e.known.runId;
  }
  e.seen.messageId = e.known.messageId;
  e.marks = [];
  delete e.markAt;
}

function addMark(e: Entry, key: string, at?: string): void {
  if (!e.marks.includes(key)) {
    e.marks.push(key);
  }
  const ms = at ? Date.parse(at) : NaN;
  if (!Number.isNaN(ms) && ms > 0) {
    (e.markAt ??= {})[key] = ms;
  }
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
        if (c.reminders?.length) {
          e.reminder = true;
        } else {
          delete e.reminder;
        }
        // When leaving Background, clear the prior Background state before recording the incoming run.
        if (e.background && !c.background) {
          delete e.background;
          clearEntry(e);
        }
        // A list read before a run's end event arrived does not take the outcome back.
        if (run && !(run.id === e.known.runId && ended(e.known) && !ended(run))) {
          e.known.runId = run.id;
          e.known.status = run.status;
        }
        if (c.background) {
          e.background = true;
          clearEntry(e);
        } else {
          const clearedAt = c.background_cleared_at ? Date.parse(c.background_cleared_at) : 0;
          if (clearedAt > (e.clearedAt ?? 0)) {
            e.clearedAt = clearedAt;
            const runAt = run ? Date.parse(run.finished_at ?? run.started_at ?? "") || 0 : 0;
            if (run && ended(run) && runAt > 0 && runAt <= clearedAt) {
              e.seen.runId = run.id;
            }
            const nextMarks = e.marks.filter((m) => (e.markAt?.[m] ?? 0) > clearedAt);
            e.marks = nextMarks;
            if (e.markAt) {
              for (const k of Object.keys(e.markAt)) {
                if (!nextMarks.includes(k)) {
                  delete e.markAt[k];
                }
              }
              if (Object.keys(e.markAt).length === 0) {
                delete e.markAt;
              }
            }
          }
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
      // A run still going at first sight is not history: its outcome is still to come.
      () => {
        const past = ended(run) ? run!.id : "";
        return { ...blank(), quiet: past, seen: { messageId: 0, runId: past } };
      },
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
      const notice = String(payload.notice ?? "");
      const bg = payload.background === true;
      update(profileId, conversationId, (e) => {
        if (bg) {
          e.background = true;
        } else if (e.background) {
          delete e.background;
          clearEntry(e);
        }
        e.known.runId = runId;
        e.known.status = status;
        if (event.kind !== "run.finished") {
          return;
        }
        if (e.background) {
          clearEntry(e);
          return;
        }
        // Watching a run start is not seeing its outcome. A finished run says whether it
        // answered in the local chat; one that did not is nothing to read.
        if (front || (finishedStatuses.has(status) && notice !== "reply")) {
          e.seen.runId = runId;
        } else if (notice === "reply") {
          addMark(e, `reply:${runId}`, event.at);
        }
      });
      break;
    }
    case "message.appended": {
      const id = Number(payload.id ?? 0);
      update(profileId, conversationId, (e) => {
        e.known.messageId = Math.max(e.known.messageId, id);
        if (front || e.background) {
          e.seen.messageId = e.known.messageId;
        }
      });
      break;
    }
    case "resident.reply":
      if (payload.audience === "local") {
        update(profileId, conversationId, (e) => {
          raise((e.reply ??= { known: zero(), seen: zero() }).known, payload as Partial<ReplyMark>);
        });
      }
      break;
    case "job.occurred":
      if (payload.background === true) {
        update(profileId, conversationId, (e) => {
          e.background = true;
          clearEntry(e);
        });
      } else if (!front && payload.status === "failed") {
        update(profileId, conversationId, (e) => {
          if (e.background) {
            delete e.background;
            clearEntry(e);
          }
          addMark(e, `job:${payload.occurrence_id ?? payload.job_id}`, event.at);
        });
      }
      break;
    case "snapshot.invalidate":
      if (payload.reason === "background_enabled") {
        update(profileId, conversationId, (e) => {
          e.background = true;
          clearEntry(e);
        });
      }
      break;
  }
}

/**
 * seen advances the watermark when a foreground conversation rendered its rows.
 * It clears replies, failed job marks and the outcome of an ended run, failed
 * included; a run still going keeps its outcome to be seen.
 */
export function seen(profileId: string, conversationId: string, messageId: number, run: { id: string; status: string } | undefined): void {
  update(profileId, conversationId, (e) => {
    e.known.messageId = Math.max(e.known.messageId, messageId);
    e.seen.messageId = e.known.messageId;
    if (ended(run)) {
      e.seen.runId = run!.id;
    }
    e.marks = [];
    delete e.markAt;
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

/** setBackgroundLocal reconciles local attention state when toggling Background. */
export function setBackgroundLocal(profileId: string, conversationId: string, background: boolean): void {
  update(profileId, conversationId, (e) => {
    if (background) {
      e.background = true;
      clearEntry(e);
      return;
    }
    // Only clear when actually leaving Background; never erase a newer foreground reply.
    if (e.background) {
      delete e.background;
      clearEntry(e);
    }
  });
}

/** attention returns the strongest kind for one conversation, or null. */
export function attention(profileId: string, conversationId: string): AttentionKind | null {
  return attentionState.value[profileId]?.[conversationId]?.reminder ? "reminder" : unseen(profileId, conversationId);
}

/** unseen is the attention that opening the conversation clears: everything but a due reminder. */
export function unseen(profileId: string, conversationId: string): Exclude<AttentionKind, "reminder"> | null {
  const e = attentionState.value[profileId]?.[conversationId];
  if (!e || e.background) {
    return null;
  }
  const pending = e.known.runId !== "" && e.known.runId !== e.quiet && e.known.runId !== e.seen.runId;
  if ((pending && failedStatuses.has(e.known.status)) || e.marks.some((m) => m.startsWith("job:"))) {
    return "failed";
  }
  if (e.resident) {
    const r = e.reply;
    return r && (r.known.message_id > r.seen.message_id || r.known.action_seq > r.seen.action_seq) ? "unread" : null;
  }
  // Only a run that answered in the local chat is a reply; tool output and child results are not.
  if (e.marks.some((m) => m.startsWith("reply:"))) {
    return "unread";
  }
  // A run that ended while the app was away (seen in a list, not as an event) says only that it finished.
  return pending && finishedStatuses.has(e.known.status) ? "finished" : null;
}

export interface AttentionRow {
  conversation: Conversation;
  kind: AttentionKind;
}

/**
 * attentionRows lists the conversations of a profile that need the owner,
 * newest first. Only the profile's loaded conversation list counts: events
 * also create entries for subagent conversations and for conversations gone
 * since, which nobody can open. A profile whose list is not loaded has none.
 */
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
