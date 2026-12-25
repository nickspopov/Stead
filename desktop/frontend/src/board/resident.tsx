// The Resident inspection tab of the Board page: a native, read-only view of the
// profile's Resident (lifecycle, last accepted context, run journal, folds, fold
// usage and cache maintenance). It reads only when the page is visible and on
// demand, never polls, and message IDs open the Resident's conversation at that
// message.
import "./resident.css";
import type { ComponentChildren } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import { stepAccepted } from "../agent/resource";
import { onUpdate } from "../bridge/events";
import type { ResidentFoldUsage, ResidentInspection, ResidentInspectionFold, ResidentInspectionPage, ResidentInspectionRun, ResidentMessageMark } from "../bridge/types";
import { isStale, ResidentInspection as readInspection } from "../bridge/wails";
import { openMessage } from "../palette/palette";
import { targets, type ProfileStore } from "../state/profile";
import { Badge, Button, Duration, IconButton, KeyValue, Num, Segmented, type Tone } from "../ui";

type View = "overview" | "journal" | "folds";
type Page<T> = ResidentInspectionPage<T>;

const visible = () => document.visibilityState !== "hidden";

const when = (iso: string | null | undefined) =>
  iso ? new Date(iso).toLocaleString("en-US", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false }) : "unknown";

const ms = (ns: number) => ns / 1e6;

const statusTone: Record<string, Tone> = { running: "accent", completed: "ok", failed: "err", cancelled: "warn", interrupted: "warn" };
const modeTone: Record<string, Tone> = { on: "ok", stopping: "warn", off: "neutral" };

/** Link opens a message of the Resident's conversation. */
function Link({ id, residentId }: { id: number; residentId: string }) {
  if (!id) return <span class="num">none</span>;
  return (
    <button type="button" class="ri-link num" aria-label={`Open message ${id}`} onClick={() => openMessage(residentId, id)}>
      #{id}
    </button>
  );
}

function MessageMark({ mark, residentId }: { mark: ResidentMessageMark | null; residentId: string }) {
  return mark ? (
    <span>
      <Link id={mark.message_id} residentId={residentId} /> · {when(mark.at)}
    </span>
  ) : (
    <span class="t3">none</span>
  );
}

function inputLabel(i: ResidentInspectionRun["inputs"][number]): string {
  return [i.kind, i.via && `via ${i.via}`, i.event, i.job_kind, i.audience, i.outcome].filter(Boolean).join(" · ");
}

function RunUsageLine({ run }: { run: ResidentInspectionRun }) {
  const u = run.usage;
  if (!u?.reported_calls) return <span class="t3">usage not reported</span>;
  return (
    <span>
      in <Num value={u.input} kind="tokens" /> · out <Num value={u.output} kind="tokens" />
      {u.cache_read != null && (
        <>
          {" "}
          · cache read <Num value={u.cache_read} kind="tokens" />
        </>
      )}
      {u.cache_write != null && (
        <>
          {" "}
          · cache write <Num value={u.cache_write} kind="tokens" />
        </>
      )}
      <span class="t3">
        {" "}
        ({u.reported_calls} of {run.model_calls} calls reported)
      </span>
    </span>
  );
}

function RunEntry({ run, residentId }: { run: ResidentInspectionRun; residentId: string }) {
  return (
    <li class="ri-entry" data-run={run.run_id}>
      <div class="ri-head">
        <Badge tone={statusTone[run.status] ?? "neutral"}>{run.status}</Badge>
        <span class="num">{when(run.started_at)}</span>
        {run.finished_at && run.started_at && <Duration ms={Date.parse(run.finished_at) - Date.parse(run.started_at)} />}
        {run.reply && <span class="t3">reply {run.reply}</span>}
      </div>
      {run.failure && <p class="ri-err">{run.failure}</p>}
      <ul class="ri-lines">
        {run.inputs.map((i) => (
          <li key={`in${i.message_id}`}>
            <span class="t3">Input</span> <Link id={i.message_id} residentId={residentId} /> {inputLabel(i) || "input"} · {when(i.at)}
          </li>
        ))}
        {run.final && (
          <li>
            <span class="t3">Final</span> <Link id={run.final.message_id} residentId={residentId} /> {run.final.empty ? "silent" : (run.final.audience ?? "")}
            {run.final.target_message_id ? (
              <>
                {" "}
                for <Link id={run.final.target_message_id} residentId={residentId} />
              </>
            ) : null}
          </li>
        )}
        {run.actions.map((a, at) => (
          <li key={`act${at}`}>
            <span class="t3">Action</span> {a.kind} to {a.audience} · {when(a.at)}
            {a.target_message_id ? (
              <>
                {" "}
                on <Link id={a.target_message_id} residentId={residentId} />
              </>
            ) : null}
          </li>
        ))}
        <li class="t2">
          {run.model_calls} model calls (<Duration ms={ms(run.model_ns)} />) · {run.tool_calls} tool calls (<Duration ms={ms(run.tool_ns)} />)
          {run.failed_calls ? ` · ${run.failed_calls} failed` : ""}
        </li>
        <li class="t2">
          <RunUsageLine run={run} />
        </li>
      </ul>
    </li>
  );
}

function FoldEntry({ fold, residentId }: { fold: ResidentInspectionFold; residentId: string }) {
  return (
    <li class="ri-entry" data-fold={fold.id}>
      <div class="ri-head">
        <Badge tone={fold.accepted ? "ok" : "neutral"}>{fold.accepted ? "Accepted" : "Prepared"}</Badge>
        <span>Level {fold.level}</span>
        <Num value={fold.text_bytes} kind="count" />
        <span class="t3">bytes · {fold.model || "model unknown"} · {when(fold.created_at)}</span>
      </div>
      <p class="ri-lines">
        From <MessageMark mark={fold.from} residentId={residentId} /> through <MessageMark mark={fold.through} residentId={residentId} />
      </p>
    </li>
  );
}

/** Pager shows one page of a list; Older follows next_before, Newer goes back one page. */
function Pager<T>({ page, depth, onOlder, onNewer, render, empty }: { page: Page<T> | undefined; depth: number; onOlder: () => void; onNewer: () => void; render: (item: T) => preact.ComponentChild; empty: string }) {
  return (
    <>
      {page && !page.items.length && <p class="board-note">{empty}</p>}
      <ol class="ri-list">{page?.items.map(render)}</ol>
      <div class="ri-pager">
        <Button size="sm" disabled={!depth} onClick={onNewer}>
          Newer
        </Button>
        <span class="t3 num">{depth ? `Page ${depth + 1}` : "Newest"}</span>
        <Button size="sm" disabled={!page?.has_more || !page.next_before} onClick={onOlder}>
          Older
        </Button>
      </div>
    </>
  );
}

function FoldUsage({ rows }: { rows: ResidentFoldUsage[] }) {
  if (!rows.length) return <p class="board-note">No fold calls yet.</p>;
  return (
    <ul class="ri-list">
      {rows.map((r) => (
        <li key={`${r.phase}\n${r.model}`} class="ri-entry">
          <div class="ri-head">
            <b>{r.phase}</b>
            <span>{r.model}</span>
          </div>
          <p class="ri-lines t2">
            {r.calls} calls · {r.errors} errors · {r.cancelled} cancelled · {r.unknown_usage} without usage · <Duration ms={ms(r.duration_ns)} />
          </p>
          <p class="ri-lines t2">
            {r.tokens ? (
              <>
                in <Num value={r.tokens.input} kind="tokens" /> · out <Num value={r.tokens.output} kind="tokens" /> · cache read <Num value={r.tokens.cache_read} kind="tokens" /> · cache write{" "}
                <Num value={r.tokens.cache_write} kind="tokens" /> <span class="t3">(over {r.reported_calls} reported calls)</span>
              </>
            ) : (
              <span class="t3">usage not reported</span>
            )}
          </p>
        </li>
      ))}
    </ul>
  );
}

const prewarmTone: Record<string, Tone> = { scheduled: "ok", warming: "accent", waiting: "neutral", paused: "warn", retention_required: "warn" };

/** Prewarm is today's cache maintenance, apart from conversation and fold usage. */
function Prewarm({ m }: { m: NonNullable<ResidentInspection["maintenance"]> }) {
  const u = m.prewarm_usage;
  const used = m.prewarm_limit > 0 || u.attempts > 0;
  return (
    <div data-prewarm={m.prewarm}>
      <KeyValue
        items={[
          { key: "State", value: <Badge tone={prewarmTone[m.prewarm] ?? "neutral"}>{m.prewarm}</Badge> },
          ...(m.prewarm_reason ? [{ key: "Reason", value: m.prewarm_reason }] : []),
          ...(used
            ? [
                { key: "Next", value: m.prewarm_next ? when(m.prewarm_next) : "none planned" },
                {
                  key: "Today (UTC)",
                  value: `${u.attempts} of ${m.prewarm_limit} requests · ${u.hits} hits · ${u.errors} errors · ${u.cancelled} cancelled · ${u.unknown_usage} without usage`,
                },
                {
                  key: "Tokens",
                  value:
                    u.attempts === 0 ? "none today" : u.attempts > u.unknown_usage ? (
                      <span>
                        in <Num value={u.input} kind="tokens" /> · out <Num value={u.output} kind="tokens" /> · cache read <Num value={u.cache_read} kind="tokens" /> · cache write{" "}
                        <Num value={u.cache_write} kind="tokens" /> <span class="t3">(over {u.attempts - u.unknown_usage} reported requests)</span>
                      </span>
                    ) : (
                      <span class="t3">usage not reported</span>
                    ),
                },
                { key: "Last", value: u.last_at ? `${u.last_outcome} · ${when(u.last_at)}` : "none today" },
              ]
            : []),
        ]}
      />
      {used && <p class="board-note">A reported cache read is not a measured saving.</p>}
    </div>
  );
}

function Overview({ data }: { data: ResidentInspection }) {
  const id = data.resident_id;
  const life = data.lifecycle;
  const act = data.activity;
  const ctx = data.context;
  const stretches = ctx?.spans.filter((s) => s.kind === "messages").length ?? 0;
  return (
    <>
      <h3 class="ri-h">Lifecycle</h3>
      {life && (
        <KeyValue
          items={[
            { key: "Mode", value: <Badge tone={modeTone[life.mode] ?? "neutral"}>{life.mode}</Badge> },
            { key: "Epoch", value: String(life.epoch) },
            { key: "On since", value: when(life.on_since) },
            ...(life.finishing ? [{ key: "Stopping", value: "finishing the current run" }] : []),
            ...(life.error ? [{ key: "Error", value: <span class="ri-err">{life.error}</span> }] : []),
          ]}
        />
      )}
      <h3 class="ri-h">Activity</h3>
      {act && (
        <KeyValue
          items={[
            { key: "Last run", value: act.last_run ? `${act.last_run.status} · ${when(act.last_run.started_at)}` : "none" },
            { key: "Last input", value: act.last_input ? <MessageMark mark={{ message_id: act.last_input.message_id, at: act.last_input.at }} residentId={id} /> : "none" },
            {
              key: "Last action",
              value: act.last_action ? `${act.last_action.kind} to ${act.last_action.audience} · ${when(act.last_action.at)}` : "none",
            },
          ]}
        />
      )}
      <h3 class="ri-h">Context</h3>
      {ctx ? (
        <KeyValue
          items={[
            { key: "Built", value: when(ctx.built_at) },
            {
              key: "Input",
              value: (
                <span>
                  <Num value={ctx.budget.estimated_input_tokens} kind="tokens" /> of <Num value={ctx.budget.input_limit} kind="tokens" />{" "}
                  <span class="t3">{ctx.budget.estimate_basis === "reported" ? "reported by the provider" : `estimate from ${ctx.budget.estimate_basis}`}</span>
                  {ctx.budget.media_tokens > 0 && <span class="t3"> · media estimate: <Num value={ctx.budget.media_tokens} kind="tokens" /></span>}
                </span>
              ),
            },
            {
              key: "History",
              value: (
                <span>
                  {ctx.history_count} messages{stretches > 1 ? ` in ${stretches} stretches` : ""}
                  {ctx.history_count ? " · " : ""}
                  {ctx.history_count ? (
                    <>
                      <Link id={ctx.history_first_id} residentId={id} /> to <Link id={ctx.history_last_id} residentId={id} />
                    </>
                  ) : null}
                </span>
              ),
            },
            { key: "Newest fold ends", value: <MessageMark mark={ctx.folded_through} residentId={id} /> },
            { key: "Folds", value: ctx.folds.length ? ctx.folds.map((f) => `L${f.level}: ${f.count}`).join(" · ") : "none" },
            { key: "Owner", value: when(ctx.owner_at) },
            { key: "Turn", value: when(ctx.turn_at) },
            { key: "Memory", value: ctx.memory_sha.slice(0, 12) || "unknown" },
          ]}
        />
      ) : (
        <p class="board-note">No accepted request yet.</p>
      )}
      <h3 class="ri-h">Fold usage</h3>
      <FoldUsage rows={data.maintenance?.fold_usage ?? []} />
      <h3 class="ri-h">Cache maintenance</h3>
      {data.maintenance && <Prewarm m={data.maintenance} />}
    </>
  );
}

const errorText = (e: unknown) => (e as { message?: string })?.message ?? String(e);
const noResident = (e: unknown) => (e as { code?: string })?.code === "not_found";

/** pageAt reads one older page of runs or folds and its section. */
const pageAt = (profileId: string, kind: "runs" | "folds", before: number) => readInspection(profileId, kind === "runs" ? before : 0, kind === "folds" ? before : 0);

/**
 * usePages keeps the cursor stack of one paginated list: an empty stack is the
 * overview's newest page, each Older pushes next_before, Newer pops.
 */
function usePages<T>(store: ProfileStore, kind: "runs" | "folds", residentId: string, newest: Page<T> | undefined, reload: number, shown: boolean, gone: () => void) {
  const [stack, setStack] = useState<number[]>([]);
  const [page, setPage] = useState<Page<T>>();
  const [error, setError] = useState("");
  const before = stack.at(-1) ?? 0;
  useEffect(() => {
    if (!before || !shown || !residentId) return;
    let live = true;
    pageAt(store.profileId, kind, before).then(
      (d) => live && (setPage(d[kind] as Page<T> | undefined), setError("")),
      (e) => live && !isStale(e) && (noResident(e) ? gone() : setError(errorText(e))),
    );
    return () => {
      live = false;
    };
  }, [store, before, reload, shown, residentId]);
  return {
    page: before ? page : newest,
    depth: stack.length,
    error,
    older: (next: number | undefined) => next && (setPage(undefined), setStack((s) => [...s, next])),
    newer: () => (setPage(undefined), setStack((s) => s.slice(0, -1))),
  };
}

/** ResidentInspectionView reads the inspection of store's profile; onGone reports that the Resident is not there. */
export function ResidentInspectionView({ store, onGone, leading }: { store: ProfileStore; onGone: () => void; leading?: ComponentChildren }) {
  const [data, setData] = useState<ResidentInspection | null>(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const [shown, setShown] = useState(visible);
  const [view, setView] = useState<View>("overview");
  const id = data?.resident_id ?? "";
  const gone = useRef(onGone);
  gone.current = onGone;

  useEffect(() => {
    const follow = () => setShown(visible());
    document.addEventListener("visibilitychange", follow);
    const off = onUpdate((envelope) => {
      if (!targets(store, envelope)) return;
      const event = envelope.event;
      const kind = event?.kind;
      if (event && (!id || event.conversation_id === id) && stepAccepted(event)) {
        setReload((n) => n + 1);
      }
      if (envelope.state === "connected" || kind === "resync" || kind === "resident.changed") setReload((n) => n + 1);
    });
    return () => {
      document.removeEventListener("visibilitychange", follow);
      off();
    };
  }, [store, id]);

  useEffect(() => {
    if (!shown) return;
    let live = true;
    readInspection(store.profileId).then(
      (d) => live && (setData(d), setError("")),
      (e) => live && !isStale(e) && (noResident(e) ? gone.current() : setError(errorText(e))),
    );
    return () => {
      live = false;
    };
  }, [store, reload, shown]);

  const runs = usePages<ResidentInspectionRun>(store, "runs", id, data?.runs, reload, shown, () => gone.current());
  const folds = usePages<ResidentInspectionFold>(store, "folds", id, data?.folds, reload, shown, () => gone.current());
  const listError = view === "journal" ? runs.error : view === "folds" ? folds.error : "";

  return (
    <div class="resident-inspection">
      <div class="board-meta t3">
        {leading}
        <b class="board-title">Resident</b>
        <span>read-only · estimates are marked</span>
        <span class="ri-view">
          <Segmented<View>
            label="Resident inspection view"
            options={[
              { value: "overview", label: "Overview" },
              { value: "journal", label: "Journal" },
              { value: "folds", label: "Folds" },
            ]}
            value={view}
            onChange={setView}
          />
        </span>
        <IconButton icon="refresh" label="Refresh" dense class="board-refresh" onClick={() => setReload((n) => n + 1)} />
      </div>
      {(error || listError) && (
        <p class="board-note err" role="status">
          {error || listError}
        </p>
      )}
      {!data ? (
        !error && <p class="board-note">Loading…</p>
      ) : (
        <div class="ri-body">
          {view === "overview" && <Overview data={data} />}
          {view === "journal" && (
            <Pager
              page={runs.page}
              depth={runs.depth}
              onOlder={() => runs.older(runs.page?.next_before)}
              onNewer={runs.newer}
              empty="No runs yet."
              render={(r: ResidentInspectionRun) => <RunEntry key={r.run_id} run={r} residentId={id} />}
            />
          )}
          {view === "folds" && (
            <Pager
              page={folds.page}
              depth={folds.depth}
              onOlder={() => folds.older(folds.page?.next_before)}
              onNewer={folds.newer}
              empty="No folds yet."
              render={(f: ResidentInspectionFold) => <FoldEntry key={f.id} fold={f} residentId={id} />}
            />
          )}
        </div>
      )}
    </div>
  );
}
