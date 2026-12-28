// Typed calls and DTOs for the background-work routes of API-8: profile-wide
// work and shells, queued input items, agent.cancel and queue.cancel. Same
// Reply contract as wails.ts: a reply from another generation or profile is
// rejected as stale.

import { generation } from "../bridge/events";
import type { BoundedText, Receipt, Reply, ShellList, Snapshot, WorkTree } from "../bridge/types";
import { staleGeneration, toError } from "../bridge/wails";

async function scoped<T>(method: string, profile: string, ...args: unknown[]): Promise<T> {
  let reply: Reply<T>;
  try {
    reply = (await window.go.main.App[method](profile, ...args)) as Reply<T>;
  } catch (err) {
    throw toError(err);
  }
  if (reply.generation !== generation.value || (reply.profile_id ?? "") !== profile) {
    throw { code: staleGeneration, message: "reply from another connection or profile", retryable: false };
  }
  return reply.data;
}

/** One admitted input that has not started yet (localapi.QueueItem). */
export interface QueueItem {
  work_id: string;
  mode: string;
  preview: BoundedText;
  created_at: string;
  /** The input sets the conversation's goal once it starts. */
  goal?: boolean;
  /** The host proved that the owner wrote the input; absent for other work, unknown sources and on older hosts. */
  owner?: boolean;
}

export interface ProfileWork {
  trees: WorkTree[];
  truncated?: boolean;
}

export type QueueSnapshot = Snapshot & { queue: Snapshot["queue"] & { items: QueueItem[] } };

/** Per-id outcome of queue.cancel, carried as a JSON object in Receipt.detail. */
export type QueueOutcome = "cancelled" | "not_pending" | "not_found";

export const ProfileWork = (p: string) => scoped<ProfileWork>("ProfileWork", p);
export const ProfileShells = (p: string) => scoped<ShellList>("ProfileShells", p);
export const QueueSnapshot = (p: string, conversationID: string) => scoped<QueueSnapshot>("Snapshot", p, conversationID, 1);
export const CancelAgent = (p: string, requestID: string, conversationID: string, childID: string) =>
  scoped<Receipt>("CancelAgent", p, requestID, conversationID, childID);
export const CancelQueued = (p: string, requestID: string, conversationID: string, workIDs: string[]) =>
  scoped<Receipt>("CancelQueued", p, requestID, conversationID, workIDs);
