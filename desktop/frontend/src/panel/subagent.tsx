// Subagent panel (spec §3.2): status, model, steps, current activity, task,
// a read-only preview of the child transcript, Open conversation and Stop.
import { useEffect, useState } from "preact/hooks";
import { useRefreshOn, useResource } from "../agent/resource";
import { unsettled, type ApiError, type WorkAgent, type WorkTree } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { conversationTitle, openChild } from "../shell/data";
import { announce, mutationBlock } from "../shell/state";
import { hhmm } from "../shell/time";
import { load, transcript } from "../state/transcript";
import type { RowItem } from "../transcript/completeness";
import { Markdown, type RowContext } from "../transcript/body";
import { EntryView } from "../transcript/ledger";
import { Button } from "../ui/Button";
import { formatDuration } from "../ui/format";
import { Icon } from "../ui/icons";
import { Avatar, Badge, Dot, Pill } from "../ui/labels";
import { Mark } from "../ui/Mark";
import { KeyValue, type KV } from "../ui/Row";
import { capabilities } from "../work/state";
import { CancelAgent } from "../work/api";
import { Frame, Loading, resourceKey, viewProps } from "./frame";

const tone: Record<string, "ok" | "warn" | "err"> = { completed: "ok", failed: "err", cancelled: "warn", interrupted: "warn" };

/** useElapsed ticks a running subagent's elapsed seconds from the moment they were fetched. */
function useElapsed(agent: WorkAgent | undefined, fetchedAt: number | null): number {
  const [now, setNow] = useState(Date.now());
  const running = agent?.status === "running";
  useEffect(() => {
    if (!running) {
      return;
    }
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [running]);
  if (!agent) {
    return 0;
  }
  return agent.elapsed_seconds * 1000 + (running && fetchedAt !== null ? Math.max(0, now - fetchedAt) : 0);
}

type Segment = { t: "msg"; key: string; text: string; at?: string } | { t: "work"; key: string; steps: number; running: boolean; items: RowItem[] };

/** segments folds the child's rows into agent messages and step groups between them; the last few are shown. */
export function segments(items: RowItem[], running: boolean, last = 6): Segment[] {
  const out: Segment[] = [];
  for (const item of items) {
    const { key, row } = item;
    if (row.kind === "assistant" && row.text?.text) {
      out.push({ t: "msg", key, text: row.text.text, at: row.created_at });
    } else if (row.kind === "step") {
      const prev = out.at(-1);
      if (prev?.t === "work") {
        prev.steps++;
        prev.items.push(item);
      } else {
        out.push({ t: "work", key, steps: 1, running: false, items: [item] });
      }
    }
  }
  const end = out.at(-1);
  if (running && end?.t === "work") {
    end.running = true;
  }
  return out.slice(-last);
}

/** WorkGroup is a folded group of the child's steps; its header opens the step rows like a run header does. */
function WorkGroup({ s, ctx, durations }: { s: Extract<Segment, { t: "work" }>; ctx: RowContext; durations: ReadonlyMap<string, number> }) {
  const [open, setOpen] = useState(false);
  return (
    <div>
      <div class={s.running ? "run-h running" : "run-h"}>
        <button type="button" class="run-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          <span class="lead">{s.running ? <Dot tone="run" /> : <Icon name={open ? "chevronDown" : "chevronRight"} size={14} />}</span>
          <b>{s.running ? "Working" : "Worked"}</b>
          <span class="sep">·</span>
          <span class="num f">
            {s.steps} step{s.steps === 1 ? "" : "s"}
          </span>
        </button>
      </div>
      {open && (
        <div class="rg">
          {s.items.map((item) => (
            <EntryView key={item.key} entry={{ t: "row", item }} ctx={ctx} durations={durations} runId="" />
          ))}
        </div>
      )}
    </div>
  );
}

function ChildTranscript({ profileId, agent }: { profileId: string; agent: WorkAgent }) {
  const store = transcript(profileId, agent.id);
  useEffect(() => void load(store), [store]);
  const rows = store.items.value.filter((i): i is RowItem => i.kind === "row");
  const shown = segments(rows, agent.status === "running");
  if (!store.loaded.value) {
    return <Loading error={store.error.value} what="transcript" />;
  }
  if (!shown.length) {
    return <p class="pnote">No messages yet.</p>;
  }
  const ctx: RowContext = { profileId, conversationId: agent.id, agentName: agent.name };
  return (
    <div class="mini">
      {shown.map((s) =>
        s.t === "msg" ? (
          <div key={s.key}>
            <div class="msg-head">
              <Mark size={16} />
              <b class="t1">{agent.name}</b>
              {s.at && <span class="time">{hhmm(Date.parse(s.at))}</span>}
            </div>
            <div class="md">
              <Markdown text={s.text} />
            </div>
          </div>
        ) : (
          <WorkGroup key={s.key} s={s} ctx={ctx} durations={store.durations.value} />
        ),
      )}
    </div>
  );
}

function Stop({ profileId, tree, agent }: { profileId: string; tree: WorkTree; agent: WorkAgent }) {
  const [requestID, setRequestID] = useState(bridge.requestID);
  const [state, setState] = useState<"" | "sending" | "sent">("");
  const [error, setError] = useState("");
  const block = mutationBlock.value;
  const stop = async () => {
    setState("sending");
    setError("");
    try {
      const receipt = await settle(() => CancelAgent(profileId, requestID, tree.root_id, agent.id));
      if (receipt.status === "pending") {
        setState("");
        setError("Outcome unknown; Stop again reuses the same request.");
        return;
      }
      setState("sent");
      announce(`Stopped subagent "${agent.name}"${receipt.detail ? ` (${receipt.detail})` : ""}`);
    } catch (e) {
      const err = e as ApiError;
      setState("");
      if (bridge.isStale(err)) {
        return;
      }
      if (!keepRequestID(err)) {
        setRequestID(bridge.requestID());
      }
      setError(err.message);
    }
  };
  return (
    <>
      <Button variant="danger" size="sm" disabled={!!block || state !== ""} tip={block || "Stop this subagent and its descendants"} onClick={() => void stop()}>
        {state === "sent" ? "Stopping…" : "Stop subagent"}
      </Button>
      {error && <span class="error">{error}</span>}
    </>
  );
}

export function SubagentView({ conversationId, childId }: { conversationId: string; childId: string }) {
  const { store, conversation } = viewProps(conversationId);
  const [res, refresh] = useResource<WorkTree>(resourceKey(store, conversationId, "work"), () => bridge.Work(store.profileId, conversationId));
  useRefreshOn(store, conversationId, ["child.changed", "run.finished"], ["work"], refresh);
  const tree = res.data;
  const agent = tree?.agents.find((a) => a.id === childId);
  const ms = useElapsed(agent, res.fetchedAt);
  if (!tree || !agent) {
    return (
      <Frame heading="Subagent">
        {tree ? <p class="pnote">This subagent is no longer listed.</p> : <Loading error={res.error} what="subagent" />}
      </Frame>
    );
  }
  const running = agent.status === "running";
  const doing = agent.progress || (agent.last_tool ? `last ${agent.last_tool}` : "");
  const facts: KV[] = [
    {
      key: "Model",
      value: (
        <>
          <span class="t1 mono">{agent.model.split("/").pop() || "—"}</span>
          {agent.thinking && <Badge>{agent.thinking}</Badge>}
        </>
      ),
    },
    { key: "Steps", value: <span class="num">{agent.tool_count}</span> },
    ...(doing ? [{ key: running ? "Doing" : "Last", value: <span class="t1 mono">{doing}</span> }] : []),
  ];
  const canStop = unsettled(agent) && capabilities().includes("agent.cancel");
  return (
    <Frame
      lead={<Avatar name={agent.name} size={20} />}
      heading={agent.name}
      foot={
        <>
          <Button size="sm" onClick={() => openChild(store, tree, agent.id)}>
            Open conversation
          </Button>
          {canStop && <Stop profileId={store.profileId} tree={tree} agent={agent} />}
        </>
      }
    >
      <div class="pstate">
        {running ? (
          <Pill tone="run" spinner>
            Running {formatDuration(ms)}
          </Pill>
        ) : (
          <Pill tone={tone[agent.status] ?? "warn"}>
            {agent.status[0].toUpperCase() + agent.status.slice(1)} · {formatDuration(ms)}
          </Pill>
        )}
        <span class="t1">Subagent of {conversation ? conversationTitle(conversation) : "this conversation"}</span>
      </div>
      <section class="sec">
        <KeyValue items={facts} />
      </section>
      {agent.activity && (
        <section class="sec">
          <div class="sec-h">
            <b>Task</b>
          </div>
          <div class="task">{agent.activity}</div>
        </section>
      )}
      {agent.error && (
        <section class="sec">
          <div class="sec-h">
            <b>Error</b>
          </div>
          <p class="pnote err">{agent.error.text}</p>
        </section>
      )}
      {agent.result && (
        <section class="sec">
          <div class="sec-h">
            <b>{unsettled(agent) ? "Latest turn" : "Report"}</b>
          </div>
          <div class="task">{agent.result.text}</div>
        </section>
      )}
      <section class="sec">
        <div class="sec-h">
          <b>Transcript</b>
          <span class="time">read-only</span>
        </div>
        <ChildTranscript profileId={store.profileId} agent={agent} />
      </section>
      {res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
    </Frame>
  );
}
