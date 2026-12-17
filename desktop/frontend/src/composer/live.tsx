// Live status line (spec §5.3): a strip on top of the composer card while the
// conversation has a running run, subagents or shells. Only the clock nodes
// re-render every second.

import { useEffect, useRef, useState } from "preact/hooks";
import { available } from "../commands/dispatcher";
import { unsettled, type Conversation } from "../bridge/types";
import { openPanel } from "../panel/state";
import { mutationBlock, running } from "../shell/state";
import { transcript } from "../state/transcript";
import { stepLabel } from "../transcript/labels";
import { profileStore } from "../state/profile";
import { openStop } from "../stop/sheet";
import { Avatar, Button, Dot, Icon, Tooltip } from "../ui";
import { capabilities, workData } from "../work/state";

const maxKids = 3;

/** elapsed renders a ticking duration in whole seconds: 14 s · 1m 13s · 2h 05m. */
export function elapsed(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) {
    return `${s} s`;
  }
  if (s < 3600) {
    return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, "0")}s`;
  }
  const m = Math.floor(s / 60);
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

/** background names the work that keeps the line up after the run: "2 subagents · 1 shell". */
function background(agents: number, shells: number): string {
  return [agents && plural(agents, "subagent"), shells && plural(shells, "shell")].filter(Boolean).join(" · ");
}

function Clock({ since, label }: { since: number; label: string }) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  return (
    <span class="live-clock num">
      {label}
      {elapsed(now - since)}
    </span>
  );
}

/** runActive answers whether the conversation's run is running, from run events or the list. */
export function runActive(profileId: string, conversation: Conversation): boolean {
  return (running.value[profileId] ?? []).includes(conversation.id) || conversation.active;
}

/** Doing is the current activity of a running run, or the model wait since the last tool. */
function Doing({ profileId, conversationId }: { profileId: string; conversationId: string }) {
  const t = transcript(profileId, conversationId);
  const newest = [...t.previews.value.values()].filter((p) => p.status === "running").sort((a, b) => b.seq - a.seq)[0];
  const item = newest ? t.items.value.find((i) => i.kind === "row" && i.row.step?.call_id === newest.call_id) : undefined;
  const code = item?.kind === "row" ? item.row.step?.code.text : undefined;
  const doing = newest ? (code !== undefined ? stepLabel(code) : { verb: newest.tool_name, object: "" }) : null;
  const waitStart = useRef(0);
  if (doing) {
    waitStart.current = 0;
  } else if (!waitStart.current) {
    waitStart.current = Date.now();
  }
  return doing ? (
    <>
      <span class="live-verb">{doing.verb}</span>
      <span class="live-object mono">{doing.object}</span>
    </>
  ) : (
    <Clock key={waitStart.current} since={waitStart.current} label="Waiting for model · " />
  );
}

export function LiveLine({ profileId, conversation }: { profileId: string; conversation: Conversation }) {
  const id = conversation.id;
  const work = workData(profileStore(profileId)).value;
  const kids = work.trees.find((t) => t.root_id === id)?.agents.filter(unsettled) ?? [];
  const shells = work.shells.filter((s) => s.running && s.conversation_id === id);
  // run.started/run.finished update `running` at once; the list catches up later.
  const active = (running.value[profileId] ?? []).includes(id);
  // The run's stored start, as in the ledger header; until the list reports the running run,
  // a provisional local start is kept so the clock never resets on a re-render.
  const provisional = useRef(0);
  const run = conversation.last_run;
  const stored = run?.status === "running" && run.started_at ? Date.parse(run.started_at) : 0;
  if (!active || stored) {
    provisional.current = 0;
  } else if (!provisional.current) {
    provisional.current = Date.now();
  }
  const since = stored || provisional.current;
  if (!active && kids.length === 0 && shells.length === 0) {
    return null;
  }
  const canStop = active && conversation.origin !== "child" && !!available("stop", capabilities());
  const block = mutationBlock.value;
  const shown = [...kids.map((a) => ({ kind: "agent" as const, a })), ...shells.map((s) => ({ kind: "shell" as const, s }))];
  const more = shown.length - maxKids;
  const backgroundRunning = shells.length > 0 || kids.some((a) => a.status === "running");
  return (
    <div class="live" data-probe="live-line" role="status">
      <Dot tone="run" />
      <b class="live-state">{active ? (run?.model_delayed ? "Delayed" : "Working") : backgroundRunning ? "Running" : "Waiting"}</b>
      <span class="live-act">
        {active ? <Clock key={since} since={since} label="" /> : <span class="t1">{background(kids.length, shells.length)}</span>}
        {active && <span class="live-sep">·</span>}
        {active && (run?.model_delayed ? <span class="live-verb">No model output yet</span> : <Doing profileId={profileId} conversationId={id} />)}
      </span>
      <span class="live-kids">
        {shown.slice(0, maxKids).map((k) =>
          k.kind === "agent" ? (
            <Tooltip key={`a-${k.a.id}`} text={`${k.a.name} · ${(k.a.status === "running" && k.a.activity) || k.a.status}`}>
              <button type="button" class="live-kid" aria-label={`Subagent ${k.a.name}`} onClick={() => openPanel({ kind: "subagent", conversationId: id, childId: k.a.id })}>
                <Avatar name={k.a.name} />
              </button>
            </Tooltip>
          ) : (
            <Tooltip key={`s-${k.s.id}`} text={k.s.command}>
              <button type="button" class="live-kid live-shell" aria-label={`Shell ${k.s.command}`} onClick={() => openPanel({ kind: "shell", conversationId: id, shellId: k.s.id })}>
                <Icon name="terminal" size={12} />
              </button>
            </Tooltip>
          ),
        )}
        {more > 0 && <span class="live-more num">+{more}</span>}
      </span>
      {canStop && (
        <Button variant="danger" size="sm" class="live-stop" disabled={!!block} tip={block || "Stop"} shortcut={block ? undefined : "⌘."} onClick={() => openStop(profileId, id)}>
          <Icon name="stop" size={14} />
          Stop
        </Button>
      )}
    </div>
  );
}
