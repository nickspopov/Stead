// Run panel (spec §3.2): duration split model/tool/idle, tokens, cache hit and
// the per-call list, from RunTiming/RunUsage and the run's events. A counter a
// provider did not report reads "Not reported", never 0.
import { useRefreshOn, useResource } from "../agent/resource";
import { modelOf, notReported, percent, readShare } from "../agent/usage";
import * as cap from "../bridge/capabilities";
import * as bridge from "../bridge/wails";
import { hhmm } from "../shell/time";
import { failureText } from "../transcript/failure";
import { formatDuration, formatTokens } from "../ui/format";
import { Icon } from "../ui/icons";
import { Pill } from "../ui/labels";
import { KeyValue, Row, type KV } from "../ui/Row";
import { Frame, Loading, resourceKey, viewProps } from "./frame";

const ms = (ns: number) => ns / 1e6;
const tone: Record<string, "run" | "ok" | "warn" | "err"> = { running: "run", completed: "ok", failed: "err" };

interface Loaded {
  run: cap.RunTimingWithUsage | undefined;
  events: cap.RunEvent[];
}

export function RunView({ conversationId, runId }: { conversationId: string; runId: string }) {
  const { store } = viewProps(conversationId);
  const [res, refresh] = useResource<Loaded>(resourceKey(store, conversationId, `run/${runId}`), async () => {
    const [timings, events] = await Promise.all([bridge.Timings(store.profileId, conversationId, 50), cap.RunEvents(store.profileId, conversationId, runId)]);
    return { run: (timings.runs as cap.RunTimingWithUsage[]).find((r) => r.run_id === runId), events: events.events };
  });
  useRefreshOn(store, conversationId, ["run.started", "run.finished"], [], refresh);
  const d = res.data;
  if (!d) {
    return (
      <Frame heading="Run">
        <Loading error={res.error} what="run" />
      </Frame>
    );
  }
  const run = d.run;
  const calls = d.events.filter((e) => e.kind === "model");
  const models = [...new Set(calls.map(modelOf).filter(Boolean))];
  const u = run?.usage;
  const label = d.events.find((e) => e.kind === "host" && e.detail.startsWith("failure: "))?.detail.slice("failure: ".length);
  const last = calls.length ? modelOf(calls[calls.length - 1]) : "";
  const failure = failureText(label, last);
  // The run counts failed model and tool calls together.
  const failedCalls = calls.filter((c) => c.status !== "ok").length;
  const failed = (n: number) => (n > 0 ? ` · ${n} failed` : "");
  const facts: KV[] = run
    ? [
        { key: "Model", value: <span class="t1 num">{`${formatDuration(ms(run.model_ns))} · ${run.model_calls} call${run.model_calls === 1 ? "" : "s"}${failed(failedCalls)}`}</span> },
        { key: "Tools", value: <span class="t1 num">{`${formatDuration(ms(run.tool_ns))} · ${run.tool_calls} call${run.tool_calls === 1 ? "" : "s"}${failed((run.failed_calls ?? 0) - failedCalls)}`}</span> },
        { key: "Idle", value: <span class="num">{formatDuration(ms(run.idle_ns))}</span> },
        { key: "Tokens", value: <span class="t1 num">{u?.reported_calls ? `${formatTokens(u.input)} in · ${formatTokens(u.output)} out` : notReported}</span> },
        { key: "Cache hit", value: <span class="t1 num">{percent(readShare(calls.map((c) => c.usage)))}</span> },
        ...(models.length ? [{ key: "Models", value: <span class="t1 mono">{models.join(", ")}</span> }] : []),
      ]
    : [];
  const status = run?.status ?? "unknown";
  return (
    <Frame lead={<Icon name="activity" size={16} />} heading={run ? `Run · ${hhmm(ms(run.started_ns))}` : "Run"}>
      {run ? (
        <div class="pstate">
          <Pill tone={tone[status] ?? "warn"} spinner={status === "running"}>
            {status[0].toUpperCase() + status.slice(1)}
            {run.wall_ns ? ` · ${formatDuration(ms(run.wall_ns))}` : ""}
          </Pill>
          <span class="t1">started {hhmm(ms(run.started_ns))}</span>
        </div>
      ) : (
        <p class="pnote">No timing recorded for this run.</p>
      )}
      {run && (
        <section class="sec">
          <KeyValue items={facts} />
        </section>
      )}
      {failure && <p class="pnote err">{failure}</p>}
      <section class="sec pcalls">
        <div class="sec-h">
          <b>Model calls</b>
          <span class="time">{calls.length}</span>
        </div>
        {calls.length ? (
          calls.map((c, i) => (
            <Row
              key={i}
              dense
              class={c.status === "ok" ? undefined : "err"}
              label={modelOf(c) || notReported}
              trail={[c.usage && `${formatTokens(c.usage.input)} → ${formatTokens(c.usage.output)}`, formatDuration(ms(c.finished_ns - c.started_ns))].filter(Boolean).join(" · ")}
            />
          ))
        ) : (
          <p class="pnote">No model calls recorded.</p>
        )}
        {u && u.cache_reported_calls > 0 && (
          <p class="pnote">
            {[u.cache_read !== undefined && `Cache read ${formatTokens(u.cache_read)}`, u.cache_write !== undefined && `write ${formatTokens(u.cache_write)}`].filter(Boolean).join(" · ")} tokens, reported by {u.cache_reported_calls} of {run?.model_calls ?? calls.length} calls.
          </p>
        )}
      </section>
      {res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
    </Frame>
  );
}
