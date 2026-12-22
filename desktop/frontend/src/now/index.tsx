// Now page (spec §3.3): Running · Waiting · Scheduled · Finished subagents (the
// last 24 h, folded) for the active profile. Rows open their object; Stop,
// Cancel queued and the job controls go through the existing stop sheet, queue
// sheet and job receipts.

import { type ComponentChildren, type JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import type { Job, WorkAgent } from "../bridge/types";
import { can, controlJob, jobsState, refreshEveryMs, refreshJobs } from "../jobs/state";
import type { JobAction } from "../jobs/api";
import { openPanel } from "../panel/state";
import { conversationTitle, selectConversation } from "../shell/data";
import { mutationBlock } from "../shell/state";
import { openStop } from "../stop/sheet";
import { attention, attentionState, unseen } from "../state/attention";
import { reading, readingKey } from "../transcript/reading";
import { setResidentView } from "../transcript/resident-mode";
import { relative } from "../shell/time";
import { activeProfileId, activeStore, profiles, type ProfileStore } from "../state/profile";
import { Button } from "../ui/Button";
import { formatDuration } from "../ui/format";
import { Icon, type IconName } from "../ui/icons";
import { Avatar, Count, Dot } from "../ui/labels";
import { Sheet } from "../ui/Sheet";
import "../ui/now.css";
import { openQueueCancel, openQueueCancelFresh } from "../work/cancel-queued";
import { openShell } from "../work/open";
import { capabilities, workData } from "../work/state";
import { agentLine, buildNow, clock, jobLine, nowSentence } from "./model";

/** useJobsFeed loads jobs on open and every 30 s while the page is shown and the window visible. */
function useJobsFeed(store: ProfileStore) {
  useEffect(() => {
    void refreshJobs(store);
    const timer = setInterval(() => {
      if (document.visibilityState === "visible") {
        void refreshJobs(store);
      }
    }, refreshEveryMs);
    return () => clearInterval(timer);
  }, [store]);
}

/** useClock re-renders every second so elapsed times tick. */
function useClock(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  return now;
}

function NowRow(props: { lead: ComponentChildren; name: string; detail: string; child?: boolean; open: () => void; actions?: ComponentChildren; id?: string }) {
  const onKey = (e: KeyboardEvent) => {
    if ((e.key === "Enter" || e.key === " ") && e.target === e.currentTarget) {
      e.preventDefault();
      props.open();
    }
  };
  return (
    <div class={props.child ? "nrow child" : "nrow"} role="button" tabIndex={0} data-id={props.id} onClick={props.open} onKeyDown={onKey}>
      <span class="lead">{props.lead}</span>
      <span class="n">{props.name}</span>
      <span class="d">{props.detail}</span>
      <span class="r" onClick={props.actions ? (e) => e.stopPropagation() : undefined}>
        {props.actions ?? <Icon name="chevronRight" size={14} />}
      </span>
    </div>
  );
}

function Group({ label, n, fold, children }: { label: string; n?: number; fold?: { open: boolean; toggle: () => void; note: string }; children: ComponentChildren }) {
  const head = (
    <>
      {label}
      {!!n && <Count n={n} />}
    </>
  );
  return (
    <div class="grp" role="group" aria-label={label}>
      <div class="gh">
        {fold ? (
          <button type="button" class="run-toggle" aria-expanded={fold.open} onClick={fold.toggle}>
            <Icon name={fold.open ? "chevronDown" : "chevronRight"} size={12} />
            {head}
            <span class="muted">{fold.note}</span>
          </button>
        ) : (
          head
        )}
      </div>
      {children}
    </div>
  );
}

const icon = (name: IconName, tone?: string) => (
  <span class={tone}>
    <Icon name={name} size={14} />
  </span>
);

function openAgent(rootId: string, childId: string) {
  selectConversation(rootId);
  openPanel({ kind: "subagent", conversationId: rootId, childId });
}


function JobActions({ store, job }: { store: ProfileStore; job: Job }) {
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const resident = store.conversations.value.find((c) => c.id === job.conversation_id)?.resident;
  const block = mutationBlock.value || (resident && resident.mode !== "on" ? "Turn on the Resident to edit this schedule." : "");
  const run = async (action: JobAction) => {
    setBusy(true);
    setConfirming(false);
    await controlJob(store, job.id, action);
    setBusy(false);
  };
  const disabled = busy || !!block;
  return (
    <>
      {job.enabled && can("job.pause") && (
        <Button variant="ghost" size="sm" disabled={disabled} tip={block || undefined} onClick={() => void run("pause")}>
          Pause
        </Button>
      )}
      {!job.enabled && can("job.resume") && (
        <Button variant="ghost" size="sm" disabled={disabled} tip={block || undefined} onClick={() => void run("resume")}>
          Resume
        </Button>
      )}
      {can("job.cancel") && (
        <Button variant="ghost" size="sm" disabled={disabled} tip={block || undefined} onClick={() => setConfirming(true)}>
          Cancel
        </Button>
      )}
      {confirming && (
        <Sheet title={`Cancel “${job.name}”?`} onClose={() => setConfirming(false)}>
          <p>Future runs and queued occurrences are cancelled; an occurrence already running continues. This cannot be undone here.</p>
          <div class="sheet-actions">
            <Button variant="danger" disabled={disabled} onClick={() => void run("cancel")}>
              Cancel job
            </Button>
            <Button onClick={() => setConfirming(false)}>Keep</Button>
          </div>
        </Sheet>
      )}
    </>
  );
}

const settled = new Set(["Paused.", "Resumed.", "Cancelled."]);

/** pendingOutcome is the last control outcome while it says more than the row's state does (sending, unknown, rejected). */
const pendingOutcome = (outcome: string | undefined) => (outcome && !settled.has(outcome) ? outcome : undefined);

function StopButton({ store, id }: { store: ProfileStore; id: string }) {
  const block = mutationBlock.value;
  if (!capabilities().includes("conversation.stop")) {
    return null;
  }
  return (
    <Button variant="danger" size="sm" disabled={!!block} tip={block || "Stop this run"} onClick={() => openStop(store.profileId, id)}>
      <Icon name="stop" size={14} />
      Stop
    </Button>
  );
}

export function NowPage(): JSX.Element {
  const store = activeStore.value;
  useJobsFeed(store);
  const now = useClock();
  const [finishedOpen, setFinishedOpen] = useState(false);
  const work = workData(store).value;
  const jobs = jobsState(store).jobs.value;
  const conversations = store.conversations.value;
  const catchUp = conversations.flatMap((c) => {
    const kind = attention(store.profileId, c.id);
    if (!kind || c.origin === "child" || c.origin === "archive") return [];
    const label = kind === "reminder" ? `Reminder: ${c.reminders?.[0]?.text ?? ""}` : kind === "failed" ? "Needs attention" : kind === "finished" ? "Run ended" : c.resident ? "New reply" : "Unread activity";
    return [{ c, kind, label }];
  }).sort((a, b) => (b.c.last_activity_at ?? "").localeCompare(a.c.last_activity_at ?? ""));
  const m = buildNow(conversations, work.trees, work.shells, jobs.data ?? [], now);
  const title = (id: string) => {
    const c = conversations.find((x) => x.id === id);
    return c ? conversationTitle(c) : "a conversation";
  };
  const name = profiles.value.find((p) => p.id === activeProfileId.value)?.name ?? "Stead";
  const since = (iso?: string) => (iso ? formatDuration(now - Date.parse(iso)) : "—");
  const agentExtra = work.fetchedAt === null ? 0 : now - work.fetchedAt;
  const canCancelQueued = capabilities().includes("queue.cancel");
  const errors = [work.error, jobs.error].filter(Boolean);

  const agentRow = (a: WorkAgent, rootId: string) => (
    <NowRow key={a.id} id={a.id} child lead={<Avatar name={a.name} />} name={a.name} detail={agentLine(a, agentExtra)} open={() => openAgent(rootId, a.id)} />
  );

  return (
    <section class="now" aria-label="Now">
      <div class="measure">
        <div class="page-h">
          <h1>Now</h1>
        </div>
        <p class="lede">{nowSentence(name, m.counts, m.scheduled.find((j) => j.enabled && j.next_at), now)}</p>
        {errors.length > 0 && <p class="lede now-error">Refresh failed: {errors.join(" · ")}</p>}

        {!!catchUp.length && (
          <Group label="Catch up" n={catchUp.length}>
            {catchUp.map(({ c, kind, label }) => (
              <NowRow key={c.id} lead={<Icon name={kind === "reminder" ? "clock" : kind === "failed" ? "alert" : "message"} size={14} />}
                name={conversationTitle(c)} detail={[label, relative(c.last_activity_at)].filter(Boolean).join(" · ")}
                open={() => {
                  const seen = unseen(store.profileId, c.id) ? attentionState.value[store.profileId]?.[c.id]?.seen.messageId : 0;
                  if (c.resident) setResidentView(store.profileId, c.id, kind === "failed" ? "activity" : "chat");
                  else if (seen) reading(readingKey(store.profileId, c.id)).startAt(seen);
                  selectConversation(c.id);
                }} />
            ))}
          </Group>
        )}
        <Group label="Running" n={m.running.length}>
          {m.running.length === 0 && <p class="now-empty">Nothing is running.</p>}
          {m.running.map(({ conversation: c, agents, shells }) => (
            <div class="now-run" key={c.id}>
              <NowRow
                id={c.id}
                lead={<Dot tone={c.active ? "run" : undefined} />}
                name={conversationTitle(c)}
                detail={[c.active ? `run ${since(c.last_run?.started_at)}` : "run finished", c.queued ? `${c.queued} queued` : ""].filter(Boolean).join(" · ")}
                open={() => selectConversation(c.id)}
                actions={c.active && c.origin !== "child" ? <StopButton store={store} id={c.id} /> : undefined}
              />
              {agents.map((a) => agentRow(a, c.id))}
              {shells.map((s) => (
                <NowRow key={s.id} id={s.id} child lead={<Icon name="terminal" size={14} />} name={s.command} detail={`shell · ${since(s.created_at)}`} open={() => openShell(store, s.conversation_id, s.id)} />
              ))}
            </div>
          ))}
        </Group>

        {m.waiting.length > 0 && (
          <Group label="Waiting" n={m.waiting.length}>
            {m.waiting.map((c) => {
              const items = work.queues[c.id];
              const preview = items?.[0]?.preview;
              const n = c.queued ?? 0;
              return (
                <NowRow
                  key={c.id}
                  id={c.id}
                  lead={<Dot />}
                  name={conversationTitle(c)}
                  detail={`${n} queued ${n === 1 ? "message" : "messages"}${preview ? ` · “${preview.text}${preview.truncated ? "…" : ""}”` : ""}`}
                  open={() => selectConversation(c.id)}
                  actions={
                    canCancelQueued ? (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={!!mutationBlock.value}
                        tip={mutationBlock.value || undefined}
                        onClick={() => (items ? openQueueCancel(store.profileId, c.id, conversationTitle(c), items) : void openQueueCancelFresh(store.profileId, c.id))}
                      >
                        Cancel
                      </Button>
                    ) : undefined
                  }
                />
              );
            })}
          </Group>
        )}

        {m.scheduled.length > 0 && (
          <Group label="Scheduled" n={m.scheduled.length}>
            {m.scheduled.map((j) => (
              <NowRow
                key={j.id}
                id={j.id}
                lead={<Icon name={j.enabled ? "clock" : "pause"} size={14} />}
                name={j.name}
                detail={pendingOutcome(jobsState(store).outcome.value[j.id]) ?? jobLine(j, now)}
                open={() => j.conversation_id && selectConversation(j.conversation_id)}
                actions={<JobActions store={store} job={j} />}
              />
            ))}
          </Group>
        )}

        {m.finishedAgents.length > 0 && (
          <Group label="Finished subagents" n={m.finishedAgents.length} fold={{ open: finishedOpen, toggle: () => setFinishedOpen(!finishedOpen), note: work.truncated ? "Last 24h · latest only" : "Last 24h" }}>
            {finishedOpen && m.finishedAgents.map(({ agent: a, rootId }) => (
              <NowRow
                key={a.id}
                id={a.id}
                lead={a.status === "completed" ? icon("check", "ok") : icon("x", a.status === "failed" ? "err" : "warn")}
                name={a.name}
                detail={[`subagent of ${title(rootId)}`, a.status === "completed" ? (a.result ? "report ready" : "") : a.status, formatDuration(a.elapsed_seconds * 1000), clock(a.finished_at!, now)].filter(Boolean).join(" · ")}
                open={() => openAgent(rootId, a.id)}
              />
            ))}
          </Group>
        )}
      </div>
    </section>
  );
}
