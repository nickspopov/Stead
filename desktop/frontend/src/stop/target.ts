// Stop dialog target (port of the former dist/stop.js), free of DOM.
// The dialog binds the run id and request id at the moment it opens. A later
// run of the same conversation never satisfies an older dialog.

import type { RunState } from "../bridge/types";

export interface StopTarget {
  runID: string;
  requestID: string;
}

/** open returns null when there is no running run to stop. */
export function open(run: RunState | null | undefined, newID: () => string): StopTarget | null {
  if (!run || run.status !== "running") {
    return null;
  }
  return { runID: run.id, requestID: newID() };
}

/** check is "ok" while the dialog's run is still running, "changed" when another run is, "finished" when none is. */
export function check(target: StopTarget, run: RunState | null | undefined): "ok" | "changed" | "finished" {
  if (!run || run.status !== "running") {
    return "finished";
  }
  return run.id === target.runID ? "ok" : "changed";
}
