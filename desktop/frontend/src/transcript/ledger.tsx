// The run ledger view (spec §5.2): a 28 px header on a rail, 24 px work rows,
// fold lines, and the end-of-run alert. Layout decisions live in runs.ts.

import { signal } from "@preact/signals";
import { Fragment, type JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import type { RunState } from "../bridge/types";
import { openPanel } from "../panel/state";
import { slots } from "../shell/slots";
import { profileStore } from "../state/profile";
import { Avatar, Button, Icon, IconButton, formatDuration } from "../ui";
import { bashDone, Body, firstLine, noticeText, type Row, type RowContext } from "./body";
import { failureText } from "./failure";
import { hhmm } from "./markers";
import type { Block, Entry, Header } from "./runs";
import { PreviewStep, StepRow } from "./step";

/** Manual open (true) / closed (false) per run id, kept for the session; never overridden. */
export const runOpen = signal<ReadonlyMap<string, boolean>>(new Map());

export function setRunsOpen(ids: string[], open: boolean): void {
  const next = new Map(runOpen.value);
  ids.forEach((id) => next.set(id, open));
  runOpen.value = next;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

/** Elapsed ticks once a second; only this node re-renders. */
function Elapsed({ since }: { since?: string }) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  return <span class="num">{since ? formatDuration(Math.max(0, now - Date.parse(since))) : ""}</span>;
}

function RunHeader({ header, ctx, allRuns }: { header: Header; ctx: RowContext; allRuns: () => string[] }) {
  const { run, running, collapsed } = header;
  const toggle = (e: MouseEvent) => {
    if (e.metaKey) {
      openPanel({ kind: "run", conversationId: ctx.conversationId, runId: run.id });
    } else {
      setRunsOpen(e.altKey ? allRuns() : [run.id], collapsed);
    }
  };
  const time = header.ms !== undefined ? formatDuration(header.ms) : "";
  const facts = [header.steps ? plural(header.steps, "step") : "", header.subagents ? plural(header.subagents, "subagent") : ""].filter(Boolean);
  return (
    <div class={`run-h${running ? " running" : ""}`} data-run={run.id}>
      <button type="button" class="run-toggle" aria-expanded={!collapsed} onClick={toggle}>
        <span class="lead">{running ? <span class="dot run" /> : <Icon name={collapsed ? "chevronRight" : "chevronDown"} size={14} />}</span>
        {running ? (
          <>
            <b>Working</b>
            <Elapsed since={run.started_at} />
          </>
        ) : (
          <b>{time ? `Worked for ${time}` : "Worked"}</b>
        )}
        {facts.map((f) => (
          <Fragment key={f}>
            <span class="sep">·</span>
            <span class="f num">{f}</span>
          </Fragment>
        ))}
        {header.failed > 0 && (
          <>
            <span class="sep">·</span>
            <span class="bad num">{header.failed} failed</span>
          </>
        )}
      </button>
      <IconButton icon="info" label="Run details" dense onClick={() => openPanel({ kind: "run", conversationId: ctx.conversationId, runId: run.id })} />
      {!collapsed && (
        <button type="button" class="act" onClick={() => setRunsOpen([run.id], false)}>
          Collapse
        </button>
      )}
    </div>
  );
}

/** LedgerRow is a non-step work row: subagent, agent message, host or job event inside a run. */
function LedgerRow({ row, ctx }: { row: Row; ctx: RowContext }) {
  const [open, setOpen] = useState(false);
  const s = row.source ?? { kind: "" };
  const text = row.text?.text ?? "";
  if (s.kind === "subagent") {
    return (
      <button type="button" class="step agentrow" onClick={() => s.id && openPanel({ kind: "subagent", conversationId: ctx.conversationId, childId: s.id })}>
        <span class="lead">
          <Avatar name={s.name ?? "?"} />
        </span>
        <span class="verb t1">agent</span>
        <span class="obj t1">
          <b>{s.name}</b> {s.update ? "update" : s.status} · {firstLine(noticeText(text))}
        </span>
        <span class="dur num">{row.created_at ? hhmm(row.created_at) : ""}</span>
      </button>
    );
  }
  const [lead, verb, line] =
    s.kind === "agent"
      ? [<Avatar name={s.name ?? "?"} />, "message", <><b>{s.name}</b> {firstLine(noticeText(text))}</>]
      : s.kind === "job"
        ? [<Icon name="clock" size={14} />, "job", <>{s.job_kind === "heartbeat" ? `heartbeat ${s.name}` : s.name}</>]
        : [<Icon name="zap" size={14} />, "host", <>{[s.event, s.event === "bash-done" ? bashDone(text) : firstLine(noticeText(text))].filter(Boolean).join(" · ")}</>];
  return (
    <>
      <button type="button" class={`step ${s.kind === "agent" ? "agentrow" : "host"}`} aria-expanded={open} onClick={() => setOpen(!open)}>
        <span class="lead">{lead}</span>
        <span class="verb t1">{verb}</span>
        <span class="obj t1">{line}</span>
        <span class="dur num">{row.created_at ? hhmm(row.created_at) : ""}</span>
      </button>
      {open && (
        <div class="ledger-body">
          <Body row={row} ctx={ctx} markdown={s.kind === "agent"} notice />
        </div>
      )}
    </>
  );
}

function FoldLine({ entry, runId }: { entry: Extract<Entry, { t: "fold" }>; runId: string }) {
  return (
    <button type="button" class="step more" data-key={entry.key} aria-expanded={false} onClick={() => setRunsOpen([runId], true)}>
      <span class="lead">
        <Icon name="chevronRight" size={14} />
      </span>
      <span class="obj t1">
        {plural(entry.count, "earlier step")}
        {entry.failed ? (
          <>
            {" · "}
            <span class="bad">{entry.failed} failed</span>
          </>
        ) : (
          " · all succeeded"
        )}
      </span>
      <span class="dur num">{entry.ms !== undefined ? formatDuration(entry.ms) : ""}</span>
    </button>
  );
}

export function EntryView({ entry, ctx, durations, runId }: { entry: Entry; ctx: RowContext; durations: ReadonlyMap<string, number>; runId: string }): JSX.Element {
  if (entry.t === "fold") {
    return <FoldLine entry={entry} runId={runId} />;
  }
  if (entry.t === "preview") {
    return (
      <div class="item" data-key={"preview:" + entry.preview.call_id}>
        <PreviewStep preview={entry.preview} />
      </div>
    );
  }
  const { item } = entry;
  const row = item.row as Row;
  return (
    <div class="item" data-key={item.key} data-id={row.id}>
      {row.step ? (
        <StepRow callId={row.id} step={row.step} profileId={ctx.profileId} conversationId={ctx.conversationId} previewDuration={durations.get(row.step.call_id)} />
      ) : (
        <LedgerRow row={row} ctx={ctx} />
      )}
    </div>
  );
}

export function Rail({ block, ctx, durations, allRuns }: { block: Extract<Block, { t: "rail" }>; ctx: RowContext; durations: ReadonlyMap<string, number>; allRuns: () => string[] }) {
  const collapsed = !!block.header?.collapsed;
  return (
    <div class={`rg${collapsed && !block.entries.length ? " collapsed" : ""}`} data-run={block.runId}>
      {block.header && <RunHeader header={block.header} ctx={ctx} allRuns={allRuns} />}
      {block.entries.map((e) => (
        <EntryView key={e.t === "row" ? e.item.key : e.t === "fold" ? e.key : "preview:" + e.preview.call_id} entry={e} ctx={ctx} durations={durations} runId={block.runId} />
      ))}
    </div>
  );
}

/** signInFor is the provider that a run failed to sign in to, when this page can start the login and no later run followed. */
function signInFor(run: RunState, ctx: RowContext): string {
  const provider = run.failed_model?.split("/")[0] ?? "";
  const last = profileStore(ctx.profileId).conversations.value.find((c) => c.id === ctx.conversationId)?.last_run;
  return run.failure === "model/sign-in" && slots.signIn?.can(provider) && (!last || last.id === run.id) ? provider : "";
}

/** RunEnd is the alert after a run that did not complete (spec §5.1 Alert). */
export function RunEnd({ run, ctx }: { run: RunState; ctx: RowContext }) {
  const provider = signInFor(run, ctx);
  const AfterRun = slots.signIn?.AfterRun;
  const details = () => openPanel({ kind: "run", conversationId: ctx.conversationId, runId: run.id });
  const at = run.finished_at ? ` · ${hhmm(run.finished_at)}` : "";
  const [tone, head, detail] =
    run.status === "failed"
      ? ["err", "Run failed", failureText(run.failure, run.failed_model, !!provider) || `The run ended with an error${at}.`]
      : run.status === "interrupted"
        ? ["warn", "Interrupted by daemon restart", `Effects may already have occurred${at}.`]
        : ["neutral", "Stopped", `The run was cancelled${at}.`];
  return (
    <div class={`errc ${tone}`} data-run={run.id}>
      <Icon name={run.status === "cancelled" ? "stop" : "alert"} size={16} />
      <b class="t1">{head}</b>
      <Button size="sm" onClick={details}>
        Details
      </Button>
      <p>{detail}</p>
      {provider && AfterRun && (
        <div class="errc-act">
          <AfterRun provider={provider} run={run} />
        </div>
      )}
    </div>
  );
}

