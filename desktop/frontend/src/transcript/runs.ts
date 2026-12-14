// Run ledger layout (spec §5.1, §5.2): a pure function from the transcript
// items to the blocks the view renders. Words, reports and owner messages are
// level 1 and never fold; work rows hang on a run rail that folds.

import type { RunState } from "../bridge/types";
import type { GapItem, Item, RowItem, TranscriptRow } from "./completeness";
import type { Preview } from "./previews";

/** Level-1 and level-3 rows outside the rail. */
export type FlowKind = "owner" | "steer" | "imported" | "assistant" | "report" | "legacy" | "event";
export type Role = FlowKind | "ledger";

/** role answers where a row goes; trigger = the first row of its run (what started it). */
export function role(row: TranscriptRow, trigger: boolean): Role {
  if (row.kind === "step") {
    return "ledger";
  }
  if (row.kind === "assistant") {
    return "assistant";
  }
  const s = row.source;
  switch (s?.kind) {
    case "owner":
      return trigger || !row.run_id ? "owner" : "steer";
    case "import":
      return "imported";
    case "subagent":
      if (!s.update && s.status !== "running" && s.status !== "started") {
        return "report";
      }
      return trigger || !row.run_id ? "event" : "ledger";
    case "host":
    case "job":
    case "agent":
    case "channel":
      return trigger || !row.run_id ? "event" : "ledger";
    default:
      return "legacy";
  }
}

export type Entry =
  | { t: "row"; item: RowItem }
  | { t: "preview"; preview: Preview }
  | { t: "fold"; key: string; count: number; ms?: number; failed: number };

export interface Header {
  run: RunState;
  running: boolean;
  /** The rail shows only the header and the rows that never fold. */
  collapsed: boolean;
  steps: number;
  subagents: number;
  failed: number;
  /** Run start to finish; else first row to last step end; undefined when unknown. */
  ms?: number;
}

export type Block =
  | { t: "gap"; item: GapItem }
  | { t: "day"; key: string; iso: string }
  | { t: "compaction"; through: number }
  | { t: "flow"; item: RowItem; kind: FlowKind; head: boolean; time: boolean }
  | { t: "rail"; key: string; runId: string; header?: Header; entries: Entry[] }
  | { t: "end"; key: string; run: RunState };

/** Running runs show this many newest work rows; older successful steps fold. */
export const liveRows = 5;
const minFold = 3;
const timeGap = 5 * 60_000;

const failedStep = (r: TranscriptRow) => r.kind === "step" && r.step?.status === "error";
/** Rows that stay visible in a collapsed run: failures, effects-unknown steps and published artifacts. */
const pinned = (r: TranscriptRow) => r.kind === "step" && (r.step?.status === "error" || r.step?.status === "interrupted" || !!(r.step as { artifacts?: unknown[] } | undefined)?.artifacts?.length);
const foldable = (e: Entry) => e.t === "row" && e.item.row.kind === "step" && e.item.row.step?.status === "ok";

export function dayKey(iso: string): string {
  return new Date(iso).toDateString();
}

interface RunInfo {
  run: RunState;
  ledger: Entry[];
  steps: Set<string>;
  subagents: Set<string>;
  failed: number;
}

/** elapsed: the run's own times, else first ledger row start to last step end (needs every time). */
function elapsed(r: RunInfo): number | undefined {
  const { started_at: from, finished_at: to } = r.run;
  if (from && to) {
    return Date.parse(to) - Date.parse(from);
  }
  const rows = r.ledger.flatMap((e) => (e.t === "row" ? [e.item.row] : []));
  const first = rows[0]?.created_at;
  const last = rows[rows.length - 1];
  if (r.run.status === "running" || !first || !last?.created_at || (last.step && last.step.duration_ms === undefined)) {
    return undefined;
  }
  return Date.parse(last.created_at) + (last.step?.duration_ms ?? 0) - Date.parse(first);
}

export interface LayoutInput {
  items: Item[];
  runs: ReadonlyMap<string, RunState>;
  previews: Preview[];
  /** summary_through of the context manifest; 0 when nothing is compacted. */
  summaryThrough: number;
  /** Manual open (true) / closed (false) per run id; absent = automatic. */
  open: ReadonlyMap<string, boolean>;
  /**
   * Ledger size per running run when the owner started reading (spec §5.2 rule 5): the fold boundary
   * stays where it was, so rows that arrive later never fold rows above them away.
   */
  freeze?: ReadonlyMap<string, number>;
}

/** Pass 1 of layout: the role of each row and the ledger (work rows and previews) of each run. */
function ledgers(items: Item[], runs: ReadonlyMap<string, RunState>, previews: Preview[]) {
  const info = new Map<string, RunInfo>();
  const roles = new Map<string, Role>();
  const entries = new Map<string, Entry>();
  const ensure = (id: string): RunInfo => {
    let r = info.get(id);
    if (!r) {
      r = { run: runs.get(id) ?? { id, status: "completed" }, ledger: [], steps: new Set(), subagents: new Set(), failed: 0 };
      info.set(id, r);
    }
    return r;
  };
  for (const item of items) {
    if (item.kind !== "row") {
      continue;
    }
    const row = item.row;
    const kind = role(row, !!row.run_id && !info.has(row.run_id));
    roles.set(item.key, kind);
    if (!row.run_id && kind !== "ledger") {
      continue;
    }
    // Work rows stored before runs were recorded share the run "": shown, never folded, no header.
    const run = ensure(row.run_id ?? "");
    if (kind === "ledger") {
      const e: Entry = { t: "row", item };
      entries.set(item.key, e);
      run.ledger.push(e);
    }
    if (row.step) {
      run.steps.add(row.step.call_id);
      run.failed += failedStep(row) ? 1 : 0;
    }
    if (row.source?.kind === "subagent" && row.source.name) {
      run.subagents.add(row.source.name);
    }
  }
  for (const p of previews) {
    const run = ensure(p.run_id);
    run.ledger.push({ t: "preview", preview: p });
    run.steps.add(p.call_id);
  }
  return { info, roles, entries };
}

/** ledgerSizes counts the ledger entries of each running run (the input of LayoutInput.freeze). */
export function ledgerSizes(items: Item[], runs: ReadonlyMap<string, RunState>, previews: Preview[]): Map<string, number> {
  const out = new Map<string, number>();
  for (const [id, r] of ledgers(items, runs, previews).info) {
    if (r.run.status === "running") {
      out.set(id, r.ledger.length);
    }
  }
  return out;
}

/** layout turns the ordered items into blocks: flow rows, run rails with folds, and markers. */
export function layout({ items, runs, previews, summaryThrough, open, freeze }: LayoutInput): Block[] {
  const { info, roles, entries } = ledgers(items, runs, previews);

  // Which ledger entries show, and which fold, per run.
  const shown = new Map<string, Set<Entry>>();
  const collapsedRuns = new Set<string>();
  for (const [id, run] of info) {
    const manual = open.get(id);
    const running = run.run.status === "running";
    const all = run.ledger;
    const visible = new Set<Entry>();
    if (all.length <= 2 || manual === true || id === "") {
      all.forEach((e) => visible.add(e));
    } else if (manual === false || !running) {
      collapsedRuns.add(id);
      all.forEach((e) => e.t === "row" && pinned(e.item.row) && visible.add(e));
    } else {
      const cut = Math.min(all.length, freeze?.get(id) ?? all.length) - liveRows;
      all.forEach((e, i) => (i >= cut || !foldable(e)) && visible.add(e));
    }
    shown.set(id, visible);
  }

  // Pass 2: walk in order, cutting rails at flow rows.
  const out: Block[] = [];
  const firstUncovered = summaryThrough > 0 ? items.findIndex((i) => i.kind === "row" && i.row.id > summaryThrough) : 0;
  const markerAt = firstUncovered === -1 ? items.length : firstUncovered;
  let day = "";
  let rail: Extract<Block, { t: "rail" }> | null = null;
  let pending: Entry[] = [];
  let lastTime = 0;
  let lastFlow: FlowKind | "" = "";
  const headed = new Set<string>();
  const spoke = new Set<string>();
  const ended = new Set<string>();

  const flushFold = () => {
    if (!rail) {
      return;
    }
    if (pending.length >= minFold) {
      const ms = pending.reduce<number | undefined>((sum, e) => {
        const d = e.t === "row" ? e.item.row.step?.duration_ms : undefined;
        return sum === undefined || d === undefined ? undefined : sum + d;
      }, 0);
      const before = info.get(rail.runId)!.ledger;
      const upto = before.indexOf(pending[pending.length - 1]);
      const failed = before.slice(0, upto + 1).filter((e) => e.t === "row" && failedStep(e.item.row)).length;
      rail.entries.push({ t: "fold", key: "fold:" + (pending[0] as { item: RowItem }).item.key, count: pending.length, ms, failed });
    } else {
      rail.entries.push(...pending);
    }
    pending = [];
  };
  const closeRail = () => {
    flushFold();
    rail = null;
  };
  const endRun = (id: string) => {
    const run = id ? info.get(id)?.run : undefined;
    closeRail();
    if (run && !ended.has(id) && (run.status === "failed" || run.status === "interrupted" || run.status === "cancelled")) {
      out.push({ t: "end", key: "end:" + id, run });
    }
    ended.add(id);
  };
  const header = (id: string): Header => {
    const r = info.get(id)!;
    return { run: r.run, running: r.run.status === "running", collapsed: collapsedRuns.has(id), steps: r.steps.size, subagents: r.subagents.size, failed: r.failed, ms: elapsed(r) };
  };
  const place = (id: string, e: Entry, keyHint: string) => {
    const visible = shown.get(id)!;
    const hidden = !visible.has(e);
    if (!rail || rail.runId !== id) {
      closeRail();
      const first = !headed.has(id);
      headed.add(id);
      if (!first && hidden) {
        return; // a later segment of a collapsed run with nothing to show: no empty rail
      }
      rail = { t: "rail", key: "run:" + id + (first ? "" : ":" + keyHint), runId: id, header: first && id ? header(id) : undefined, entries: [] };
      out.push(rail);
    }
    if (!hidden) {
      flushFold();
      rail.entries.push(e);
    } else if (!collapsedRuns.has(id) && foldable(e)) {
      pending.push(e);
    }
  };

  let currentRun = "";
  items.forEach((item, i) => {
    if (i === markerAt && i > 0) {
      closeRail();
      out.push({ t: "compaction", through: summaryThrough });
    }
    if (item.kind === "gap") {
      if (currentRun) {
        endRun(currentRun);
      }
      currentRun = "";
      out.push({ t: "gap", item });
      return;
    }
    const row = item.row;
    const runId = row.run_id ?? "";
    if (currentRun && runId !== currentRun) {
      endRun(currentRun);
    }
    currentRun = runId;
    if (row.created_at && dayKey(row.created_at) !== day) {
      if (day) {
        closeRail();
        out.push({ t: "day", key: "day:" + item.key, iso: row.created_at });
      }
      day = dayKey(row.created_at);
    }
    const kind = roles.get(item.key)!;
    const at = row.created_at ? Date.parse(row.created_at) : 0;
    if (kind === "ledger") {
      place(runId, entries.get(item.key)!, item.key);
    } else {
      closeRail();
      // The agent's head shows once per run (once per stretch of words outside runs).
      const head = kind === "assistant" && (runId ? !spoke.has(runId) : lastFlow !== "assistant");
      if (kind === "assistant" && runId) {
        spoke.add(runId);
      }
      out.push({ t: "flow", item, kind, head, time: kind !== "owner" || !lastTime || at - lastTime >= timeGap });
      lastFlow = kind;
    }
    if (at) {
      lastTime = at;
    }
  });
  if (markerAt === items.length && items.length > 0 && summaryThrough > 0) {
    closeRail();
    out.push({ t: "compaction", through: summaryThrough });
  }
  for (const p of previews) {
    const run = info.get(p.run_id)!;
    const e = run.ledger.find((x) => x.t === "preview" && x.preview === p)!;
    if (currentRun !== p.run_id) {
      if (currentRun) {
        endRun(currentRun);
      }
      currentRun = p.run_id;
    }
    place(p.run_id, e, "preview:" + p.call_id);
  }
  if (currentRun) {
    endRun(currentRun);
  }
  return out;
}
