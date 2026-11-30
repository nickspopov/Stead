// Host resources sampling (spec §6.3): polls HostResources every 5 s while the
// window is visible, connected and the daemon advertises host.resources; keeps
// the last 16 samples and the elevated state; derives what the block shows.

import { effect, signal, untracked } from "@preact/signals";
import { generation } from "../bridge/events";
import type { HostResources } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { info } from "../shell/data";
import { connection } from "../state/profile";
import { formatBytes, formatPercent } from "../ui";
import { cpuElevated, elevatedSamples, historySize, pollMs, rssElevated, staleMs } from "./thresholds";

export interface Elevation {
  cpu: boolean;
  mem: boolean;
  cpuHigh: number;
  cpuLow: number;
  memLow: number;
}

export const calm: Elevation = { cpu: false, mem: false, cpuHigh: 0, cpuLow: 0, memLow: 0 };

/** nextElevation: CPU turns on after 3 samples ≥ 200%, memory at once at ≥ 2 GB; each clears after 3 samples below. */
export function nextElevation(e: Elevation, s: HostResources): Elevation {
  const n = { ...e };
  if (s.cpu_percent != null) {
    const high = s.cpu_percent >= cpuElevated;
    n.cpuHigh = high ? e.cpuHigh + 1 : 0;
    n.cpuLow = high ? 0 : e.cpuLow + 1;
    n.cpu = e.cpu ? n.cpuLow < elevatedSamples : n.cpuHigh >= elevatedSamples;
  }
  const highMem = s.rss_bytes >= rssElevated;
  n.memLow = highMem ? 0 : e.memLow + 1;
  n.mem = highMem || (e.mem && n.memLow < elevatedSamples);
  return n;
}

export const history = signal<HostResources[]>([]);
export const latest = signal<HostResources | null>(null);
export const elevation = signal<Elevation>(calm);
/** The last fetch failed (the daemon is not answering). */
export const failed = signal(false);
/** Time of the last poll tick; staleness is judged against it. */
export const now = signal(Date.now());

export const capable = () => (info.value?.capabilities ?? []).includes("host.resources");

/** record adds a sample; a repeated sample (same sampled_at) is not a new one. */
export function record(s: HostResources): void {
  failed.value = false;
  latest.value = s;
  if (s.status === "unavailable") {
    return;
  }
  const last = history.value[history.value.length - 1];
  if (last?.sampled_at === s.sampled_at) {
    return;
  }
  history.value = [...history.value, s].slice(-historySize);
  elevation.value = nextElevation(elevation.value, s);
}

export function resetResources(): void {
  history.value = [];
  latest.value = null;
  elevation.value = calm;
  failed.value = false;
}

/** startPolling samples now and every 5 s while visible, connected and capable; returns the stop function. */
export function startPolling(fetch: () => Promise<HostResources> = bridge.HostResources): () => void {
  let timer: ReturnType<typeof setInterval> | undefined;
  const active = () => document.visibilityState === "visible" && connection.value === "connected" && capable();
  // One request at a time, so samples arrive in order; nothing is recorded after stop.
  let busy = false;
  let stopped = false;
  const tick = async () => {
    now.value = Date.now();
    if (busy) {
      return;
    }
    busy = true;
    try {
      const s = await fetch();
      if (!stopped) {
        record(s);
      }
    } catch (err) {
      if (!stopped && !bridge.isStale(err)) {
        failed.value = true;
      }
    } finally {
      busy = false;
    }
  };
  const schedule = () => {
    clearInterval(timer);
    timer = undefined;
    if (active()) {
      void tick();
      timer = setInterval(() => void tick(), pollMs);
    }
  };
  document.addEventListener("visibilitychange", schedule);
  // A new connection generation is a new daemon attach: its samples start a new history.
  let attached = generation.peek();
  const dispose = effect(() => {
    connection.value;
    info.value;
    if (generation.value !== attached) {
      attached = generation.value;
      untracked(resetResources);
    }
    untracked(schedule);
  });
  return () => {
    stopped = true;
    dispose();
    clearInterval(timer);
    document.removeEventListener("visibilitychange", schedule);
  };
}

export type Phase = "measuring" | "ok" | "elevated" | "stale" | "offline" | "unavailable";

export interface View {
  phase: Phase;
  cpu: string;
  mem: string;
  foot: string;
  dot?: "ok" | "warn";
  cpuWarn: boolean;
  memWarn: boolean;
  dim: boolean;
  reason?: string;
  spark: number[];
  rss: number;
}

const clock = (iso: string) => new Date(iso).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });

/** ago: "2 s" · "18 s" · "3 min". */
export function ago(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min`;
}

export interface ViewInput {
  capable: boolean;
  connection: string;
  failed: boolean;
  latest: HostResources | null;
  history: HostResources[];
  elevation: Elevation;
  now: number;
}

/** view decides the state of the block (spec §6.3 state table). */
export function view(i: ViewInput): View {
  const last = i.history[i.history.length - 1];
  const cpus = i.history.flatMap((s) => (s.cpu_percent == null ? [] : [s.cpu_percent]));
  // Bars keep their width from the first value on: the missing history is an empty baseline.
  const spark = cpus.length ? [...Array<number>(historySize - cpus.length).fill(0), ...cpus] : [];
  const base: View = {
    phase: "ok",
    cpu: formatPercent(last?.cpu_percent),
    mem: formatBytes(last?.rss_bytes),
    foot: last ? `Host · ${last.processes} ${last.processes === 1 ? "process" : "processes"}` : "Measuring…",
    cpuWarn: false,
    memWarn: false,
    dim: false,
    spark,
    rss: last?.rss_bytes ?? 0,
  };
  if (!i.capable || i.latest?.status === "unavailable") {
    return { ...base, phase: "unavailable", cpu: "—", mem: "—", foot: "Host · unavailable", spark: [], rss: 0, reason: i.capable ? i.latest?.reason || "The daemon cannot sample host processes." : "This daemon does not report host resources." };
  }
  if (i.connection === "reconnecting" || i.failed) {
    return { ...base, phase: "offline", cpu: "—", mem: "—", spark: [], rss: 0, dot: "warn", dim: true, foot: last ? `Reconnecting… last seen ${clock(last.sampled_at)}` : "Reconnecting…" };
  }
  if (!last) {
    return { ...base, phase: "measuring", cpu: "—", mem: "—" };
  }
  const age = i.now - Date.parse(last.sampled_at);
  if (age > staleMs) {
    return { ...base, phase: "stale", dim: true, foot: `Last sampled ${ago(age)} ago` };
  }
  if (last.cpu_percent == null) {
    return { ...base, phase: "measuring", foot: "Measuring…", memWarn: i.elevation.mem };
  }
  const { cpu, mem } = i.elevation;
  return { ...base, phase: cpu || mem ? "elevated" : "ok", dot: "ok", cpuWarn: cpu, memWarn: mem };
}

export const currentView = () =>
  view({ capable: capable(), connection: connection.value, failed: failed.value, latest: latest.value, history: history.value, elevation: elevation.value, now: now.value });

export interface ProcRow {
  key: string;
  label: string;
  cpu: number | null;
  rss: number;
  open?: () => void;
}

export interface ProcGroup {
  label: string;
  rows: ProcRow[];
  /** An owner under Agent work. */
  sub?: boolean;
}

export interface Links {
  /** Title of a conversation the owner can open, else undefined. */
  title(profileId: string, conversationId: string): string | undefined;
  openConversation(profileId: string, conversationId: string): void;
  openShell(profileId: string, conversationId: string, shellId: string): void;
}

/** Stead's own processes in this order, each labelled with its role. */
const steadRoles: [string, string][] = [
  ["daemon", "daemon"],
  ["provider", "provider bridge"],
  ["mcp", "MCP"],
  ["kernel", "kernel"],
  ["other", ""],
];

const addCPU = (a: number | null, b: number | null) => (a == null ? b : b == null ? a : a + b);

/**
 * groups builds the popover: Stead (daemon, provider bridges, MCP, kernels per
 * conversation, the rest) and Agent work (the shells agents started, summed per
 * shell, under the conversation or subagent that owns them).
 */
export function groups(s: HostResources, links: Links): ProcGroup[] {
  const stead: ProcRow[] = [];
  for (const [role, word] of steadRoles) {
    for (const p of s.rows.filter((r) => r.role !== "shell" && (steadRoles.some(([g]) => g === r.role) ? r.role : "other") === role)) {
      const profile = p.profile_id ?? "";
      const conv = p.conversation_id;
      const known = role === "kernel" && conv ? links.title(profile, conv) : undefined;
      const title = p.conversation_title || known;
      stead.push({
        key: String(p.pid),
        label: role === "kernel" && title ? `Kernel · ${title}` : word ? `${p.name} · ${word}` : p.name,
        cpu: p.cpu_percent,
        rss: p.rss_bytes,
        open: known && conv ? () => links.openConversation(profile, conv) : undefined,
      });
    }
  }
  const owners = new Map<string, ProcGroup>();
  const shells = new Map<string, ProcRow>();
  for (const p of s.rows.filter((r) => r.role === "shell")) {
    const key = p.shell_id ?? String(p.pid);
    const row = shells.get(key);
    if (row) {
      row.cpu = addCPU(row.cpu, p.cpu_percent);
      row.rss += p.rss_bytes;
      continue;
    }
    const profile = p.profile_id ?? "";
    const conv = p.conversation_id;
    const shell = p.shell_id;
    const next: ProcRow = { key: `shell:${key}`, label: p.command || "command", cpu: p.cpu_percent, rss: p.rss_bytes };
    if (conv && shell) {
      next.open = () => links.openShell(profile, conv, shell);
    }
    shells.set(key, next);
    const owner = `${profile}/${conv ?? ""}`;
    let group = owners.get(owner);
    if (!group) {
      group = { label: p.conversation_title || "Unknown conversation", rows: [], sub: true };
      owners.set(owner, group);
    }
    group.rows.push(next);
  }
  // Owners that share a title (two subagents named worker) stay apart, told by their id.
  const titles = [...owners.values()].map((g) => g.label);
  for (const [key, g] of owners) {
    if (titles.indexOf(g.label) !== titles.lastIndexOf(g.label)) {
      g.label = `${g.label} · ${key.split("/")[1].slice(0, 6)}`;
    }
  }
  const out: ProcGroup[] = stead.length ? [{ label: "Stead", rows: stead }] : [];
  if (shells.size) {
    out.push({ label: `Agent work · ${shells.size} ${shells.size === 1 ? "shell" : "shells"}`, rows: [] }, ...owners.values());
  }
  return out;
}

/** alertLine says which threshold the host crossed. */
export function alertLine(e: Elevation): string {
  const parts: string[] = [];
  if (e.cpu) {
    parts.push(`CPU over ${cpuElevated}%`);
  }
  if (e.mem) {
    parts.push(`Memory over ${formatBytes(rssElevated)}`);
  }
  return parts.join(" · ");
}
