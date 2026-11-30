// Context pieces shared by the side panel (src/panel/context.tsx) and the
// Agent sheet: the compaction request, the estimate basis and the explainer.

import { useEffect, useState } from "preact/hooks";
import * as cap from "../bridge/capabilities";
import { compactDraft, compactionView, draftFor, openCompact, requestCompaction, requestedFor } from "../agent/compaction";
import { info } from "../shell/data";
import type { ConversationProps } from "../shell/slots";
import { mutationBlock } from "../shell/state";
import { hhmm } from "../shell/time";
import { Button } from "../ui/Button";

export const explainer =
  "The model sees committed memory, a rolling summary and the most recent history. When the estimate exceeds the input limit, or when you request it, older history is replaced by a tool-free summary at the next safe model-request boundary. SQLite history is never deleted. A failed compaction leaves the previous projection intact.";

/** Compaction is the last attempt, the request button and its confirm form (Context panel). */
export function Compaction({ props, state }: { props: ConversationProps; state: cap.ContextState | null }) {
  const { store, conversation } = props;
  const req = requestedFor(store, conversation.id).value;
  const draft = draftFor(store, conversation.id);
  const [focus, setFocus] = useState(draft ?? "");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (draft !== null) {
      setFocus(draft);
    }
  }, [draft]);

  const view = compactionView(state, req);
  let line: string;
  if (view.kind === "pending") {
    line = "Pending — applies at the next model request";
  } else if (view.kind === "attempt") {
    const a = view.state.last_attempt!;
    const when = a.completed_at ? `completed ${hhmm(Date.parse(a.completed_at))}` : "time unknown";
    line = `${a.status} · ${a.attempts} attempt${a.attempts === 1 ? "" : "s"} · ${a.status === "failed" ? a.error || "no detail" : when}`;
  } else {
    line = state ? "none yet" : "";
  }
  const capable = (info.value?.capabilities ?? []).includes("context.compact");
  const blocked = mutationBlock.value || (!conversation.writable ? "This conversation is read-only here." : "");

  async function submit() {
    setBusy(true);
    setNote("");
    const result = await requestCompaction(store, conversation.id, focus.trim(), state?.last_attempt);
    setBusy(false);
    if ("ok" in result) {
      setFocus("");
      setNote("Requested; applies at the next model request.");
    } else if ("unknown" in result) {
      setNote("Outcome unknown. Request again — the same request id will not run twice.");
    } else {
      setNote(result.error);
    }
  }

  return (
    <div class="insp-compaction">
      <div class="sec-h">
        <b>Compaction</b>
      </div>
      <p class="pnote">
        Last: <span class={`compaction-${view.kind}`}>{line}</span>
      </p>
      {capable && draft === null && (
        <div class="sheet-actions">
          <Button size="sm" disabled={!!blocked} tip={blocked || undefined} onClick={() => openCompact(store, conversation.id, "")}>
            Request compaction…
          </Button>
        </div>
      )}
      {capable && draft !== null && (
        <form
          class="insp-confirm"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <label class="form-label">
            Focus for the summary (optional)
            <textarea class="field" rows={2} maxLength={4096} value={focus} onInput={(e) => setFocus(e.currentTarget.value)} />
          </label>
          <p class="pnote">Compaction applies at the next model request, not now.</p>
          <div class="sheet-actions">
            <Button variant="ghost" size="sm" onClick={() => (setNote(""), (compactDraft.value = null))}>
              Cancel
            </Button>
            <Button variant="primary" size="sm" type="submit" disabled={busy || !!blocked} tip={blocked || undefined}>
              Request compaction
            </Button>
          </div>
        </form>
      )}
      {note && (
        <p class="pnote" role="status">
          {note}
        </p>
      )}
    </div>
  );
}

export const estimateCaption = (b: cap.ContextBudget | undefined) =>
  b?.estimate_basis === "usage" ? "last provider-reported prompt + byte estimate of later messages" : "byte estimate, not a provider count";
