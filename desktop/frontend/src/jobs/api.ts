// Typed calls for the job routes of API-9a (occurrences, job.pause/resume/cancel).
// Same Reply contract as bridge/wails.ts: a reply from another generation or
// profile is rejected as stale.

import { generation } from "../bridge/events";
import type { Occurrence, Receipt, Reply } from "../bridge/types";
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

/** OccurrenceList is GET …/jobs/{id}/occurrences, newest first, at most 50. */
export interface OccurrenceList {
  job_id: string;
  occurrences: Occurrence[];
  truncated?: boolean;
}

export type JobAction = "pause" | "resume" | "cancel";

export const Occurrences = (p: string, jobID: string) => scoped<OccurrenceList>("Occurrences", p, jobID);
export const JobControl = (p: string, requestID: string, jobID: string, action: JobAction) =>
  scoped<Receipt>("JobControl", p, requestID, jobID, action);
