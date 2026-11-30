// Live tool previews from tool.started / tool.finished (spec §3.1). They live
// apart from committed rows: the committed tool message is the truth. A preview
// goes away once a committed step with the same call_id has its result, or
// when its run finishes and the final catch-up has run.

import type { ApiEvent } from "../bridge/types";

export interface Preview {
  call_id: string;
  run_id: string;
  tool_name: string;
  status: "running" | "ok" | "error" | "cancelled";
  duration_ms?: number;
  /** Arrival order, for previews that have no committed row yet. */
  seq: number;
}

interface ToolPayload {
  run_id: string;
  call_id: string;
  tool_name: string;
  status?: "ok" | "error" | "cancelled";
  duration_ms?: number;
}

export type Previews = ReadonlyMap<string, Preview>;

/** applyTool answers the previews after a tool event, or null when it is not one. */
export function applyTool(previews: Previews, event: ApiEvent): Map<string, Preview> | null {
  if (event.kind !== "tool.started" && event.kind !== "tool.finished") {
    return null;
  }
  const p = event.payload as ToolPayload;
  const next = new Map(previews);
  const old = next.get(p.call_id);
  next.set(p.call_id, {
    call_id: p.call_id,
    run_id: p.run_id,
    tool_name: p.tool_name,
    status: event.kind === "tool.finished" ? p.status ?? "ok" : old?.status ?? "running",
    duration_ms: p.duration_ms ?? old?.duration_ms,
    seq: old?.seq ?? event.seq,
  });
  return next;
}

/** dropCommitted removes previews whose call has a committed result; null when nothing changed. */
export function dropCommitted(previews: Previews, committed: (callID: string) => boolean): Map<string, Preview> | null {
  const next = new Map([...previews].filter(([id]) => !committed(id)));
  return next.size === previews.size ? null : next;
}

/** dropRun removes the previews of a finished run; null when nothing changed. */
export function dropRun(previews: Previews, runID: string): Map<string, Preview> | null {
  const next = new Map([...previews].filter(([, p]) => p.run_id !== runID));
  return next.size === previews.size ? null : next;
}
