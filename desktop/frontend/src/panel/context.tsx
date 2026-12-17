// Context panel (spec §3.2): how full the model's window is and why, what the
// model sees, how the figure was measured, compaction and Compact now, and the
// raw state for debugging. Only reported facts: no thresholds are derived.
import { Freshness, stepAccepted, useRefreshOn, useResource } from "../agent/resource";
import * as cap from "../bridge/capabilities";
import { dispatch } from "../commands/dispatcher";
import { info, shownConversation } from "../shell/data";
import { formatBytes, formatTokens } from "../ui/format";
import { Button } from "../ui/Button";
import { Icon } from "../ui/icons";
import { Badge } from "../ui/labels";
import { KeyValue } from "../ui/Row";
import { basisOf, budgetFacts, headline, summaryOf, type BudgetFacts } from "./context-facts";
import { Action, capable, CompactionBlock, copyText, Disclosure, Fact, Legend, showBoundary, WindowBar } from "./context-parts";
import { Frame, Loading, resourceKey, viewProps } from "./frame";
import { openPanel } from "./state";

function Breakdown({ f }: { f: BudgetFacts }) {
  if (f.managed) {
    return (
      <Legend
        items={[
          { swatch: "cx-used", label: "In context", tip: `What the next model request would send, in ${f.unit}.`, value: formatTokens(f.used) },
          { swatch: "cx-free", label: "Model window", tip: "The context window of this model. The provider manages the context, so no input limit is enforced.", value: formatTokens(f.window) },
        ]}
      />
    );
  }
  return (
    <>
      <Legend
        items={[
          { swatch: `cx-used ${f.state}`, label: "In context", tip: `What the next model request would send, in ${f.unit}: system prompt, memory, summary and recent history.`, value: formatTokens(f.used) },
          { swatch: "cx-free", label: "Free input", tip: "Input still available below the input limit.", value: formatTokens(Math.max(0, f.limit - f.used)) },
          { swatch: "cx-reserve", label: "Reply reserve", tip: "Kept free for the model's answer; never used for input.", value: formatTokens(f.reserve) },
          { swatch: "cx-safety", label: "Safety margin", tip: "Slack for counting error between the estimate and the provider.", value: formatTokens(f.safety) },
        ]}
      />
      <p class="pnote sm">{`${formatTokens(f.window)} window − ${formatTokens(f.reserve)} reply − ${formatTokens(f.safety)} safety = ${formatTokens(f.limit)} input limit.`}</p>
    </>
  );
}

export function ContextView({ conversationId }: { conversationId: string }) {
  const { store, conversation } = viewProps(conversationId);
  const [res, refresh] = useResource<cap.ContextState>(resourceKey(store, conversationId, "context"), () => cap.Context(store.profileId, conversationId));
  useRefreshOn(store, conversationId, ["run.finished", "memory.committed"], ["context", "model"], refresh, conversation?.resident ? stepAccepted : undefined);
  if (!capable("context")) {
    return (
      <Frame lead={<Icon name="layers" size={16} />} heading="Context">
        <p class="pnote">This daemon does not report context state.</p>
      </Frame>
    );
  }
  const d = res.data;
  const resident = !!conversation?.resident;
  const shown = shownConversation(store)?.id === conversationId;
  const body = () => {
    if (!d) {
      return <Loading error={res.error} what="context" />;
    }
    if (resident && d.budget.input_limit === 0) {
      return <p class="pnote">No accepted step yet.</p>;
    }
    const b = d.budget;
    const m = d.current_manifest;
    const f = budgetFacts(b, resident);
    const basis = basisOf(b, resident);
    const summary = summaryOf(m);
    const unit = f.unit === "bytes" ? " bytes" : "";
    return (
      <>
        <section class="sec">
          <div class="pbig">
            {formatTokens(f.used)}
            {unit} <span class="f">{`of ${formatTokens(f.managed ? f.window : f.limit)} ${f.managed ? "window" : "input"} · ${Math.round(f.share * 100)}%`}</span>
          </div>
          <WindowBar f={f} />
          <p class={`cx-head ${f.state}`}>{headline(f, resident)}</p>
          <Breakdown f={f} />
        </section>
        <section class="sec">
          <div class="sec-h">
            <b>How it's measured</b>
            <Freshness resource={res} onRefresh={refresh} label="context" />
          </div>
          <div class="pline">
            <Badge tone={basis.exact ? "ok" : "neutral"}>{basis.exact ? "Exact" : "Estimate"}</Badge>
            <span class="t1">{basis.label}</span>
          </div>
          <p class="pnote">{basis.detail}</p>
          {resident && <p class="pnote">These figures describe the Resident's last accepted step, not a new projection.</p>}
          {conversation?.active && !resident && <p class="pnote">A run is active: the figure updates when it ends. Refresh measures it now.</p>}
        </section>
        <section class="sec">
          <div class="sec-h">
            <b>What the model sees</b>
          </div>
          <Fact
            icon="book"
            name="Memory"
            action={
              capable("memory") && (
                <Button size="sm" variant="ghost" onClick={() => dispatch("memory", "", { profileId: store.profileId, conversationId }, info.value?.capabilities ?? [])}>
                  Open
                </Button>
              )
            }
          >
            {m.memory_sha ? `Revision ${m.memory_sha.slice(0, 7)}: root files in full; files in folders are listed for the model to read on demand.` : "No committed memory revision."}
          </Fact>
          <Fact
            icon="layers"
            name={summary.kind === "folds" ? "Folds" : "Summary"}
            action={
              summary.kind === "summary" &&
              shown && (
                <Button size="sm" variant="ghost" onClick={() => showBoundary(store, conversationId, summary.through)}>
                  Show
                </Button>
              )
            }
          >
            {summary.kind === "none"
              ? "None: no older history has been summarized."
              : summary.kind === "summary"
                ? `Messages up to ${summary.through} are replaced by one rolling summary.`
                : `${summary.count} ${summary.count === 1 ? "fold summarizes" : "folds summarize"} older history; the newest ends at message ${summary.newest}.`}
          </Fact>
          <Fact icon="message" name="Recent history">
            {`${m.history_count} ${m.history_count === 1 ? "message" : "messages"} verbatim${summary.kind === "none" ? "" : summary.kind === "summary" ? " after the summary" : ", some may precede the newest fold"}.`}
          </Fact>
          {b.image_bytes > 0 && (
            <Fact icon="film" name="Images and audio">
              {`${formatBytes(b.image_bytes)} of the ${formatBytes(b.image_bytes_limit)} the provider bridge admits.`}
            </Fact>
          )}
          <div class="pacts">
            <Action icon="fileText" label="Instructions and skills" hint="Details" onClick={() => openPanel({ kind: "details", conversationId }, true)} />
          </div>
        </section>
        {conversation && <CompactionBlock store={store} conversation={conversation} state={d} managed={f.managed} />}
        <Disclosure label="Diagnostics">
          <KeyValue
            items={[
              { key: "Conversation", value: <span class="t1 mono">{conversationId}</span> },
              { key: "Basis", value: <span class="t1 mono">{b.estimate_basis || "—"}</span> },
              ...(f.managed ? [{ key: "Managed by", value: <span class="t1">Provider (unbounded)</span> }] : []),
              { key: "Estimate", value: <span class="t1 num">{`${f.used.toLocaleString("en-US")} ${f.unit}`}</span> },
              { key: "Memory", value: <span class="t1 mono">{m.memory_sha || "—"}</span> },
              { key: "Prompt", value: <span class="t1 mono">{`v${m.prompt_version}`}</span> },
              { key: "Status", value: <span class="t1 mono">{`${d.status}${d.pending ? " · pending" : ""}`}</span> },
              ...(d.last_attempt ? [{ key: "Attempt", value: <span class="t1 mono">{`${d.last_attempt.status}${d.last_attempt.kind ? ` · ${d.last_attempt.kind}` : ""} · through ${d.last_attempt.through}`}</span> }] : []),
              ...(b.image_tokens_per_image ? [{ key: "Per image", value: <span class="t1 num">{`${formatTokens(b.image_tokens_per_image)} tokens reserved`}</span> }] : []),
            ]}
          />
          <div class="pbtns">
            <Button size="sm" onClick={() => copyText(JSON.stringify(d, null, 2), "Context diagnostics")}>
              Copy as JSON
            </Button>
          </div>
        </Disclosure>
      </>
    );
  };
  return (
    <Frame lead={<Icon name="layers" size={16} />} heading="Context">
      {body()}
      {d && resident && d.budget.input_limit === 0 && conversation && <CompactionBlock store={store} conversation={conversation} state={d} managed={d.budget.unbounded === true} />}
      {d && res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
    </Frame>
  );
}
