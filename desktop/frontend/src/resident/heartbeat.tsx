// Resident heartbeat: the owner schedules a heartbeat job with explicit
// consent; existing heartbeat jobs are managed with the ordinary job controls.

import { useEffect, useState } from "preact/hooks";
import type { ApiError, Job, Resident, ResidentHeartbeatRequest } from "../bridge/types";
import * as bridge from "../bridge/wails";
import type { JobAction } from "../jobs/api";
import { can, controlJob, jobsState, refreshJobs } from "../jobs/state";
import { keepRequestID } from "../composer/receipts";
import { jobLine } from "../now/model";
import { LocalSheet } from "../shell/local-sheet";
import { mutationBlock } from "../shell/state";
import { profileStore, type ProfileStore } from "../state/profile";
import { Button } from "../ui";
import "../ui/agent.css";
import "./heartbeat.css";

export const INTERVALS = [
  { seconds: 30 * 60, label: "Every 30 minutes" },
  { seconds: 3600, label: "Every hour" },
  { seconds: 3 * 3600, label: "Every 3 hours" },
  { seconds: 6 * 3600, label: "Every 6 hours" },
  { seconds: 12 * 3600, label: "Every 12 hours" },
  { seconds: 24 * 3600, label: "Every day" },
];

export const CONSENT =
  "Each heartbeat is a real run of the Resident on its current model and may use provider quota. The Resident may answer with silence.";

const notOn = "The Resident is not On; its heartbeat can be paused, resumed or cancelled only while it is On.";

type Draft = Omit<ResidentHeartbeatRequest, "request_id">;

// A request whose outcome is unknown keeps its id and payload, across closing
// the sheet, so a retry is the same request and never a second job.
const unsettled = new Map<string, ResidentHeartbeatRequest>();

const isHeartbeat = (resident: Resident) => (j: Job) => j.kind === "heartbeat" && j.conversation_id === resident.id && !j.cancelled;

function JobRow({ store, job, outcome, locked, visible }: { visible: boolean; store: ProfileStore; job: Job; outcome?: string; locked: boolean }) {
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  useEffect(() => { if (!visible) setConfirming(false); }, [visible]);
  const block = mutationBlock.value || (locked ? notOn : "");
  const off = busy || !!block;
  const run = async (action: JobAction) => {
    setBusy(true);
    setConfirming(false);
    await controlJob(store, job.id, action);
    setBusy(false);
  };
  return (
    <div class="rh-job" role="group" aria-label={job.name}>
      <div class="rh-job-text">
        <span class="t1">{job.name}</span>
        <span class="as-note">{jobLine(job)}</span>
        {outcome && <span class="as-note">{outcome}</span>}
      </div>
      <span class="rh-acts">
        {job.enabled && can("job.pause") && (
          <Button size="sm" disabled={off} tip={block || undefined} onClick={() => void run("pause")}>
            Pause
          </Button>
        )}
        {!job.enabled && can("job.resume") && (
          <Button size="sm" disabled={off} tip={block || undefined} onClick={() => void run("resume")}>
            Resume
          </Button>
        )}
        {can("job.cancel") && (
          <Button size="sm" disabled={off} tip={block || undefined} onClick={() => setConfirming(true)}>
            Cancel…
          </Button>
        )}
      </span>
      {confirming && (
        <LocalSheet title={`Cancel “${job.name}”?`} onClose={() => setConfirming(false)}>
          <p>Future heartbeats stop; a run already in progress continues. This cannot be undone here.</p>
          <div class="sheet-actions">
            <Button variant="danger" disabled={off} onClick={() => void run("cancel")}>
              Cancel heartbeat
            </Button>
            <Button onClick={() => setConfirming(false)}>Keep</Button>
          </div>
        </LocalSheet>
      )}
    </div>
  );
}

export function ResidentHeartbeatControls({ profileId, resident, disabled, visible = true }: { visible?: boolean; profileId: string; resident: Resident; disabled: boolean }) {
  const store = profileStore(profileId);
  const key = `${store.generation}/${profileId}/${resident.id}`;
  const pending = unsettled.get(key);
  const [draft, setDraft] = useState<Draft>(() => pending ?? { id: resident.id, epoch: resident.epoch, name: "Heartbeat", prompt: "", interval_seconds: 3600, confirm: true });
  const [consent, setConsent] = useState(!!pending);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  useEffect(() => {
    void refreshJobs(store);
  }, [store]);

  const state = jobsState(store);
  const jobs = state.jobs.value;
  const mine = (jobs.data ?? []).filter(isHeartbeat(resident));
  const block = mutationBlock.value;
  const off = disabled || resident.mode !== "on";
  const locked = off || busy || !!pending;
  const set = (patch: Partial<Draft>) => setDraft({ ...draft, ...patch });

  const schedule = async () => {
    const request = unsettled.get(key) ?? { ...draft, id: resident.id, epoch: resident.epoch, prompt: draft.prompt.trim(), request_id: bridge.requestID() };
    unsettled.set(key, request);
    setBusy(true);
    setMessage("Scheduling…");
    try {
      await bridge.ResidentHeartbeat(profileId, request);
      unsettled.delete(key);
      setMessage("Heartbeat scheduled. Its first run comes after one interval; nothing runs now.");
      setConsent(false);
      setDraft({ ...draft, prompt: "" });
      await refreshJobs(store);
    } catch (err) {
      const e = err as ApiError;
      if (keepRequestID(e)) {
        setMessage(`Outcome unknown: ${e.message}. Trying again sends the same request.`);
      } else {
        unsettled.delete(key);
        setMessage(e?.message ?? String(err));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <section class="as-sec rh" aria-label="Heartbeat">
      <header class="as-sec-h">
        <h3 class="t1">Heartbeat</h3>
      </header>
      <p class="as-note">A heartbeat wakes the Resident on a schedule. Opening the Resident never starts one. All jobs are also listed on the Now page.</p>
      {jobs.error && <p class="as-note err">Jobs are unavailable: {jobs.error}</p>}
      {jobs.data === null && !jobs.error && <p class="as-note">Loading jobs…</p>}
      {mine.map((j) => (
        <JobRow key={j.id} visible={visible} store={store} job={j} outcome={state.outcome.value[j.id]} locked={off} />
      ))}
      {off && mine.length > 0 && <p class="as-note">{notOn}</p>}
      {jobs.data !== null && mine.length > 0 && !pending && <p class="as-note">A heartbeat is already scheduled. Cancel it to schedule a different one.</p>}
      {jobs.data !== null && (mine.length === 0 || pending) && (
        <div class="rh-form">
          {off && <p class="as-note">The Resident is not On; a heartbeat can be scheduled only while it is On.</p>}
          <label class="as-label" for="rh-name">
            Name
          </label>
          <input id="rh-name" class="field-input" value={draft.name} disabled={locked} onInput={(e) => set({ name: (e.target as HTMLInputElement).value })} />
          <label class="as-label" for="rh-interval">
            Interval
          </label>
          <select id="rh-interval" class="field-input" value={draft.interval_seconds} disabled={locked} onChange={(e) => set({ interval_seconds: Number((e.target as HTMLSelectElement).value) })}>
            {INTERVALS.map((i) => (
              <option key={i.seconds} value={i.seconds}>
                {i.label}
              </option>
            ))}
          </select>
          <label class="as-label" for="rh-prompt">
            What each heartbeat asks
          </label>
          <textarea
            id="rh-prompt"
            class="field"
            rows={3}
            value={draft.prompt}
            disabled={locked}
            placeholder="For example: look at what changed since your last run and decide whether anything needs my attention."
            onInput={(e) => set({ prompt: (e.target as HTMLTextAreaElement).value })}
          />
          <label class="check-row rh-consent" for="rh-consent">
            <input id="rh-consent" type="checkbox" checked={consent} disabled={locked} onChange={(e) => setConsent((e.target as HTMLInputElement).checked)} />
            <span>{CONSENT}</span>
          </label>
          <span class="rh-acts">
            <Button
              variant="primary"
              disabled={off || busy || !!block || !consent || !draft.prompt.trim() || !draft.name.trim()}
              tip={block || undefined}
              onClick={() => void schedule()}
            >
              {pending ? "Try again" : "Schedule heartbeat"}
            </Button>
          </span>
        </div>
      )}
      {message && (
        <p class="as-note" role="status">
          {message}
        </p>
      )}
    </section>
  );
}
