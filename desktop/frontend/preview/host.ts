// Host resources fixture (spec §6.1, §6.3): one sample per HostResources call.

import type { HostProcess, HostResources } from "../src/bridge/types";

/** Phases of the resources block (§6.3); "sequence" walks measuring → ok → elevated → stale → offline. */
export const phases = ["measuring", "ok", "elevated", "stale", "offline", "unavailable"] as const;
export type Phase = (typeof phases)[number] | "sequence";

/** The phase of each HostResources call in "sequence" mode: elevated needs three samples in a row. */
const sequence: Phase[] = ["measuring", "ok", "ok", "elevated", "elevated", "elevated", "stale", "offline"];

const MB = 1 << 20;
const started = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();

type Row = Omit<HostProcess, "cpu_percent"> & { cpu: number };

function rows(profile: string, elevated: boolean): Row[] {
  const base: Row[] = [
    { pid: 4242, ppid: 1, role: "daemon", name: "stead", profile_id: "", cpu: 1.8, rss_bytes: 96 * MB, started_at: started(600) },
    { pid: 4310, ppid: 4242, role: "provider", name: "node", profile_id: profile, cpu: 4.2, rss_bytes: 142 * MB, started_at: started(600) },
    { pid: 5120, ppid: 4242, role: "kernel", name: "python3.13", profile_id: profile, conversation_id: "c-live", conversation_title: "UI v2 — design round", cpu: elevated ? 176.5 : 21.5, rss_bytes: (elevated ? 6800 : 188) * MB, started_at: started(14) },
    { pid: 5188, ppid: 4242, role: "kernel", name: "python3.13", profile_id: profile, conversation_id: "c-memory", cpu: 0.4, rss_bytes: 121 * MB, started_at: started(95) },
    { pid: 5302, ppid: 4242, role: "kernel", name: "python3.13", profile_id: profile, conversation_id: "c-release", cpu: 0, rss_bytes: 87 * MB, started_at: started(55) },
    { pid: 31694, ppid: 5120, role: "shell", name: "bash", profile_id: profile, conversation_id: "c-live", conversation_title: "UI v2 — design round", shell_id: "08597cf0", command: "go test", cpu: elevated ? 48 : 9.6, rss_bytes: (elevated ? 2400 : 34) * MB, started_at: started(1) },
    { pid: 31702, ppid: 31694, role: "shell", name: "go", profile_id: profile, conversation_id: "c-live", conversation_title: "UI v2 — design round", shell_id: "08597cf0", command: "go test", cpu: elevated ? 9 : 0.3, rss_bytes: (elevated ? 3100 : 12) * MB, started_at: started(1) },
    { pid: 4388, ppid: 4242, role: "mcp", name: "linear-mcp-server-with-a-long-executable-name", profile_id: profile, cpu: 0.1, rss_bytes: 58 * MB, started_at: started(600) },
    { pid: 4401, ppid: 4242, role: "other", name: "git", profile_id: profile, cpu: 0, rss_bytes: 6 * MB, started_at: started(0.2) },
  ];
  if (elevated) {
    for (let i = 0; i < 90; i++) {
      base.push({ pid: 40_000 + i, ppid: 31702, role: "shell", name: "go-test-worker", profile_id: profile, conversation_id: "c-live", conversation_title: "UI v2 — design round", shell_id: "08597cf0", command: "go test", cpu: 0, rss_bytes: 1 * MB, started_at: started(0.5) });
    }
  }
  return base;
}

/**
 * hostResources answers the HostResources binding for the current phase.
 * "offline" rejects like a dropped connection; "stale" keeps returning the
 * same old sample; the first sample of a process has no CPU value.
 */
export function hostResources(profile: string) {
  let calls = 0;
  let frozen: HostResources | null = null;
  const state = { phase: "ok" as Phase };
  const sample = (): HostResources => {
    const phase = state.phase === "sequence" ? sequence[Math.min(calls, sequence.length - 1)] : state.phase;
    const first = calls === 0 || phase === "measuring";
    calls++;
    if (phase === "offline") {
      throw JSON.stringify({ code: "unavailable", message: "The daemon connection is lost.", retryable: true });
    }
    if (phase === "unavailable") {
      return { sampled_at: new Date().toISOString(), status: "unavailable", reason: "ps exited 1: operation not permitted", cpu_percent: null, rss_bytes: 0, processes: 0, kernels: 0, rows: [] };
    }
    if (phase === "stale" && frozen) {
      return frozen;
    }
    const all = rows(profile, phase === "elevated");
    const jitter = phase === "elevated" ? 1 : 1 + 0.15 * Math.sin(calls);
    const list = all.map(({ cpu, ...r }) => ({ ...r, cpu_percent: first ? null : Math.round(cpu * jitter * 10) / 10 }));
    const out: HostResources = {
      sampled_at: new Date(Date.now() - (phase === "stale" ? 18_000 : 0)).toISOString(),
      status: "ok",
      cpu_percent: first ? null : Math.round(list.reduce((s, r) => s + (r.cpu_percent ?? 0), 0) * 10) / 10,
      rss_bytes: phase === "elevated" ? Math.round(12.4 * 1024 * MB) : list.reduce((s, r) => s + r.rss_bytes, 0),
      processes: list.length,
      kernels: list.filter((r) => r.role === "kernel").length,
      rows: [...list].sort((a, b) => b.rss_bytes - a.rss_bytes).slice(0, 100),
      truncated: list.length > 100 || undefined,
    };
    frozen = out;
    return out;
  };
  return { state, sample };
}
