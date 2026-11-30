// Jobs data per profile store: the job list (shown on the Now page
// §3.3) and pause/resume/cancel through command receipts.

import { signal, type Signal } from "@preact/signals";
import type { ApiError, Envelope, Job, Receipt } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { info } from "../shell/data";
import { activeStore, isCurrent, targets, type ProfileStore } from "../state/profile";
import { JobControl, type JobAction } from "./api";

export const refreshEveryMs = 30_000;

export interface Loaded<T> {
  data: T | null;
  error: string;
  fetchedAt: number | null;
  loading: boolean;
}

export interface JobsState {
  jobs: Signal<Loaded<Job[]>>;
  /** Outcome line of the last control command per job id. */
  outcome: Signal<Record<string, string>>;
}

const empty = <T>(): Loaded<T> => ({ data: null, error: "", fetchedAt: null, loading: false });

const states = new WeakMap<ProfileStore, JobsState>();

export function jobsState(store: ProfileStore): JobsState {
  let s = states.get(store);
  if (!s) {
    s = { jobs: signal(empty()), outcome: signal({}) };
    states.set(store, s);
  }
  return s;
}

const message = (err: unknown) => (err as ApiError)?.message ?? String(err);

// load runs one read into target; a reply that arrives after a newer read or
// after the store's generation is gone is dropped, and a failure keeps the data.
function loader<T>(target: (s: JobsState) => Signal<Loaded<T>>) {
  const seqs = new WeakMap<ProfileStore, number>();
  return async (store: ProfileStore, read: () => Promise<T>) => {
    const n = (seqs.get(store) ?? 0) + 1;
    seqs.set(store, n);
    const sig = target(jobsState(store));
    sig.value = { ...sig.value, loading: true };
    try {
      const data = await read();
      if (seqs.get(store) === n && isCurrent(store)) {
        sig.value = { data, error: "", fetchedAt: Date.now(), loading: false };
      }
    } catch (err) {
      if (seqs.get(store) === n && isCurrent(store) && !bridge.isStale(err)) {
        sig.value = { ...sig.value, error: message(err), loading: false };
      }
    }
  };
}

const loadJobs = loader((s) => s.jobs);

export const can = (capability: string) => (info.value?.capabilities ?? []).includes(capability);

/** refreshJobs refetches the job list. */
export async function refreshJobs(store: ProfileStore): Promise<void> {
  await loadJobs(store, async () => (await bridge.Jobs(store.profileId)).jobs);
}

// One request id per (job, action) until its outcome is known, so a retry
// after an unknown outcome is applied once.
const requests = new Map<string, string>();

const done: Record<JobAction, string> = { pause: "Paused.", resume: "Resumed.", cancel: "Cancelled." };

function setOutcome(store: ProfileStore, jobID: string, text: string) {
  const s = jobsState(store);
  s.outcome.value = { ...s.outcome.value, [jobID]: text };
}

/**
 * controlJob sends job.pause, job.resume or job.cancel and waits for a
 * definitive receipt. The list is refetched afterwards: the receipt says the
 * command was applied, the list shows the resulting state.
 */
export async function controlJob(store: ProfileStore, jobID: string, action: JobAction): Promise<Receipt | null> {
  const key = `${store.generation}/${store.profileId}/${jobID}/${action}`;
  const rid = requests.get(key) ?? bridge.requestID();
  requests.set(key, rid);
  setOutcome(store, jobID, "Sending…");
  let receipt: Receipt;
  try {
    receipt = await settle(() => JobControl(store.profileId, rid, jobID, action));
  } catch (err) {
    if (!keepRequestID(err as ApiError)) {
      requests.delete(key);
    }
    setOutcome(store, jobID, keepRequestID(err as ApiError) ? `Outcome unknown: ${message(err)}. Trying again reuses the same request.` : message(err));
    return null;
  }
  if (receipt.status === "pending") {
    setOutcome(store, jobID, "Outcome unknown: the daemon has not settled the command. Trying again reuses the same request.");
    return receipt;
  }
  requests.delete(key);
  setOutcome(store, jobID, receipt.status === "rejected" ? receipt.detail || "The daemon rejected the command." : done[action]);
  await refreshJobs(store);
  return receipt;
}

/** jobsEnvelope refreshes the active profile's jobs, once loaded, when a job fires, a run ends or the daemon reconnects. */
export function jobsEnvelope(envelope: Envelope): void {
  const store = activeStore.value;
  if (!targets(store, envelope) || jobsState(store).jobs.value.data === null) {
    return;
  }
  const kind = envelope.event?.kind;
  if (kind === "job.occurred" || kind === "run.finished" || envelope.state === "connected") {
    void refreshJobs(store);
  }
}
