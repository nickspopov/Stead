// Context pieces shared by the side panel (src/panel/context.tsx) and the
// Agent sheet: the compaction request, the estimate basis and the explainer.

import { useState } from "preact/hooks";
import * as cap from "../bridge/capabilities";
import { compactionView, requestCompaction, requestedFor, resultNote } from "../agent/compaction";
import { info } from "../shell/data";
import type { ConversationProps } from "../shell/slots";
import { mutationBlock } from "../shell/state";
import { hhmm } from "../shell/time";
import { Button } from "../ui/Button";

export const explainer =
  "The model sees committed memory, a rolling summary and the most recent history. At 75% of the context window the model is warned once; at 80%, or when a request would exceed the input limit, older history is replaced by a tool-free summary at the next safe model-request boundary; Compact now does it at once, or when the active run ends. SQLite history is never deleted. A failed compaction leaves the previous projection intact.";

/** Compaction is the last attempt and the Compact now button (Context panel). */
export function Compaction({ props, state }: { props: ConversationProps; state: cap.ContextState | null }) {
  const { store, conversation } = props;
  const req = requestedFor(store, conversation.id).value;
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);

  const view = compactionView(state, req);
  let line: string;
  if (view.kind === "pending") {
    line = "Compacting…";
  } else if (view.kind === "attempt") {
    const a = view.state.last_attempt!;
    const when = a.completed_at ? `completed ${hhmm(Date.parse(a.completed_at))}` : "time unknown";
    line = `${a.status} · ${a.attempts} attempt${a.attempts === 1 ? "" : "s"} · ${a.status === "failed" ? a.error || "no detail" : when}`;
  } else if (view.kind === "failed") {
    line = "failed before a summary attempt · see the daemon log";
  } else {
    line = state ? "none yet" : "";
  }
  const capable = (info.value?.capabilities ?? []).includes("context.compact");
  const blocked = mutationBlock.value || (!conversation.writable ? "This conversation is read-only here." : "");

  async function submit() {
    setBusy(true);
    setNote("");
    const result = await requestCompaction(store, conversation.id, "");
    setBusy(false);
    // The status line above follows the request; only problems need a note.
    setNote("ok" in result ? "" : resultNote(result));
  }

  return (
    <div class="insp-compaction">
      <div class="sec-h">
        <b>Compaction</b>
      </div>
      <p class="pnote">
        Last: <span class={`compaction-${view.kind}`}>{line}</span>
      </p>
      {capable && (
        <div class="sheet-actions">
          <Button size="sm" disabled={busy || view.kind === "pending" || !!blocked} tip={blocked || undefined} onClick={() => void submit()}>
            Compact now
          </Button>
        </div>
      )}
      {note && (
        <p class="pnote" role="status">
          {note}
        </p>
      )}
    </div>
  );
}

const basisCaptions: Record<cap.ContextBudget["estimate_basis"], string> = {
  reported: "Provider-reported input for the last accepted step.",
  usage: "Estimate: last provider-reported prompt plus subsequent changes.",
  calibrated: "Estimate from earlier provider usage; the system prompt or layout has changed since.",
  bytes: "Byte estimate, not a provider count.",
};

export const estimateCaption = (b: cap.ContextBudget) => basisCaptions[b.estimate_basis];
