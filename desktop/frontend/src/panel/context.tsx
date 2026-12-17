// Context panel (spec §3.2): the input estimate as one number and a meter, the
// budget split, the last compaction, Compact now…, and the estimate basis.
import { stepAccepted, useRefreshOn, useResource } from "../agent/resource";
import * as cap from "../bridge/capabilities";
import { Compaction, estimateCaption } from "../inspector/context";
import { info } from "../shell/data";
import { formatTokens } from "../ui/format";
import { Icon } from "../ui/icons";
import { Meter } from "../ui/meters";
import { KeyValue } from "../ui/Row";
import { Frame, Loading, resourceKey, viewProps } from "./frame";

export function ContextView({ conversationId }: { conversationId: string }) {
  const { store, conversation } = viewProps(conversationId);
  const [res, refresh] = useResource<cap.ContextState>(resourceKey(store, conversationId, "context"), () => cap.Context(store.profileId, conversationId));
  useRefreshOn(store, conversationId, ["run.finished", "memory.committed"], ["context", "model"], refresh, conversation?.resident ? stepAccepted : undefined);
  if (!(info.value?.capabilities ?? []).includes("context")) {
    return (
      <Frame heading="Context">
        <p class="pnote">This daemon does not report context state.</p>
      </Frame>
    );
  }
  const d = res.data;
  const b = d?.budget;
  const m = d?.current_manifest;
  const pct = b && b.input_limit > 0 ? Math.round((b.estimated_input_tokens / b.input_limit) * 100) : null;
  return (
    <Frame lead={<Icon name="layers" size={16} />} heading="Context">
      {!b || !m ? (
        <Loading error={res.error} what="context" />
      ) : conversation?.resident && b.input_limit === 0 ? (
        <p class="pnote">No accepted step yet.</p>
      ) : (
        <>
          <section class="sec">
            <div class="pbig">
              {formatTokens(b.estimated_input_tokens)} <span class="f">of {formatTokens(b.input_limit)} input · {pct ?? "—"}%</span>
            </div>
            <Meter value={(pct ?? 0) / 100} tone={pct !== null && pct >= 70 ? "warn" : "accent"} lg label="Context used" />
            <p class="pnote">{estimateCaption(b)}</p>
          </section>
          <section class="sec">
            <KeyValue
              items={[
                { key: "Window", value: <span class="num">{formatTokens(b.context_tokens)}</span> },
                { key: "Reserved", value: <span class="num">{formatTokens(b.reserved_output_tokens)} output</span> },
                { key: "Safety", value: <span class="num">{formatTokens(b.safety_tokens)}</span> },
                { key: "History", value: <span class="t1 num">{`${m.history_count} messages${foldedNote(m)}`}</span> },
                { key: "Memory", value: <span class="t1 mono">{m.memory_sha.slice(0, 7)}</span> },
                { key: "Prompt", value: <span class="t1 mono">v{m.prompt_version}</span> },
              ]}
            />
          </section>
        </>
      )}
      {conversation && (
        <section class="sec">
          <Compaction props={{ store, conversation }} state={d ?? null} />
        </section>
      )}
      {d && res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
    </Frame>
  );
}

/** foldedNote names the cumulative summary's end, or the Resident's folds, whose newest end does not bound what is folded. */
function foldedNote(m: cap.ContextState["current_manifest"]): string {
  if (m.fold_count > 0) {
    return ` · ${m.fold_count} ${m.fold_count === 1 ? "fold" : "folds"}, newest ends at ${m.summary_through}`;
  }
  return m.summary_through > 0 ? ` · summary ≤ ${m.summary_through}` : "";
}
