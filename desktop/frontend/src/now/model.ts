// Now page model (spec §3.3): pure functions from conversations, work, shells
// and jobs to the groups and the lede sentence.

import { unsettled, type Conversation, type Job, type Shell, type WorkAgent, type WorkTree } from "../bridge/types";
import { formatDuration } from "../ui/format";

export interface RootRow {
  conversation: Conversation;
  agents: WorkAgent[];
  shells: Shell[];
}

/** A settled, not deleted subagent that finished within finishedWindowMs. */
export interface FinishedAgent {
  agent: WorkAgent;
  rootId: string;
}

export interface NowModel {
  running: RootRow[];
  waiting: Conversation[];
  scheduled: Job[];
  finishedAgents: FinishedAgent[];
  counts: { conversations: number; subagents: number; shells: number };
}

/** rootOf maps a conversation id to its root through the work trees: a subagent to its tree's root, anything else to itself. */
export function rootOf(trees: WorkTree[]): (id: string) => string {
  const roots = new Map(trees.flatMap((t) => t.agents.map((a) => [a.id, t.root_id] as const)));
  return (id) => roots.get(id) ?? id;
}

export const finishedWindowMs = 24 * 3600_000;

const sameDay = (a: Date, b: Date) => a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();

/** workingRoots are the conversations with a subagent or shell still running, whether or not they run themselves. */
export function workingRoots(trees: WorkTree[], shells: Shell[]): Set<string> {
  const root = rootOf(trees);
  return new Set([
    ...trees.filter((t) => t.agents.some(unsettled)).map((t) => t.root_id),
    ...shells.filter((s) => s.running).map((s) => root(s.conversation_id)),
  ]);
}

/** buildNow groups the profile's work. A root is running when its run is active or a subagent or shell of it runs. */
export function buildNow(conversations: Conversation[], trees: WorkTree[], shells: Shell[], jobs: Job[], now = Date.now()): NowModel {
  const runningAgents = new Map<string, WorkAgent[]>();
  const finishedAgents: FinishedAgent[] = [];
  for (const tree of trees) {
    for (const a of tree.agents) {
      if (unsettled(a)) {
        runningAgents.set(tree.root_id, [...(runningAgents.get(tree.root_id) ?? []), a]);
      } else if (a.status !== "deleted" && a.finished_at && now - Date.parse(a.finished_at) <= finishedWindowMs) {
        finishedAgents.push({ agent: a, rootId: tree.root_id });
      }
    }
  }
  // Shells are listed by their owner, which may be a subagent; Now groups them under its root.
  const root = rootOf(trees);
  const runningShells = new Map<string, Shell[]>();
  for (const s of shells.filter((s) => s.running)) {
    const r = root(s.conversation_id);
    runningShells.set(r, [...(runningShells.get(r) ?? []), s]);
  }
  const working = workingRoots(trees, shells);
  const running = conversations
    .filter((c) => c.active || working.has(c.id))
    .map((c) => ({ conversation: c, agents: runningAgents.get(c.id) ?? [], shells: runningShells.get(c.id) ?? [] }));
  const runningSet = new Set(running.map((r) => r.conversation.id));
  return {
    running,
    waiting: conversations.filter((c) => !runningSet.has(c.id) && (c.queued ?? 0) > 0),
    scheduled: jobs.filter((j) => !j.cancelled).sort((a, b) => (a.next_at ?? "\uffff").localeCompare(b.next_at ?? "\uffff")),
    finishedAgents: finishedAgents.sort((a, b) => Date.parse(b.agent.finished_at!) - Date.parse(a.agent.finished_at!)),
    counts: {
      conversations: running.length,
      subagents: running.reduce((n, r) => n + r.agents.length, 0),
      shells: running.reduce((n, r) => n + r.shells.length, 0),
    },
  };
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

/** clock is "21:30 CET" today and "Sat 09:00 CET" on another day; the zone is always named. */
export function clock(iso: string, now = Date.now()): string {
  const at = new Date(iso);
  const time = at.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", timeZoneName: "short" });
  return sameDay(at, new Date(now)) ? time : `${at.toLocaleDateString("en-GB", { weekday: "short" })} ${time}`;
}

/** nowSentence is the lede: what runs, or idle with the next scheduled job. */
export function nowSentence(name: string, counts: NowModel["counts"], next?: Job, now = Date.now()): string {
  if (counts.conversations === 0) {
    return next?.next_at ? `${name} is idle. Next: ${next.name} at ${clock(next.next_at, now)}.` : `${name} is idle.`;
  }
  const parts = [plural(counts.conversations, "conversation")];
  if (counts.subagents) parts.push(plural(counts.subagents, "subagent"));
  if (counts.shells) parts.push(plural(counts.shells, "shell"));
  return `${name} is working in ${parts.join(" · ")}`;
}

function every(seconds: number): string {
  if (seconds % 3600 === 0) return seconds === 3600 ? "hourly" : `every ${seconds / 3600} h`;
  if (seconds % 60 === 0) return `every ${seconds / 60} min`;
  return `every ${seconds} s`;
}

/** schedule describes when a job runs: "every 30 min", "daily 09:00", or the cron expression. */
export function schedule(job: Job): string {
  if (job.kind === "once" || (!job.cron && !job.interval_seconds)) {
    return "once";
  }
  if (job.interval_seconds) {
    return every(job.interval_seconds);
  }
  const daily = /^(\d{1,2}) (\d{1,2}) \* \* \*$/.exec(job.cron!.trim());
  return daily ? `daily ${daily[2].padStart(2, "0")}:${daily[1].padStart(2, "0")}` : `cron ${job.cron}`;
}

export function jobLine(job: Job, now = Date.now()): string {
  const parts = [schedule(job)];
  parts.push(!job.enabled ? "paused" : job.next_at ? `next ${clock(job.next_at, now)}` : "no next run");
  return parts.join(" · ");
}

/** shortModel drops the provider prefix: "anthropic/claude-fable-5-2" → "claude-fable-5-2". */
export const shortModel = (model: string) => model.slice(model.lastIndexOf("/") + 1);

export function agentLine(a: WorkAgent, extraMs = 0): string {
  // Only a running child's elapsed time grows; otherwise it is the range of its last finished turn.
  const parts = [a.status, shortModel(a.model), formatDuration(a.elapsed_seconds * 1000 + (a.status === "running" ? extraMs : 0))];
  if (a.tool_count) parts.push(plural(a.tool_count, "step"));
  return parts.filter(Boolean).join(" · ");
}
