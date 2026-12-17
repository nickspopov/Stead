// Conversation details panel (spec §3.2): where the agent works, what it is
// doing now, which model it runs, what a run started now would load, and the
// identifiers for debugging. ⌘I with nothing selected opens it.
import { useEffect, useRef } from "preact/hooks";
import { openAgent } from "../agent";
import { useRefreshOn, useResource } from "../agent/resource";
import * as cap from "../bridge/capabilities";
import { unsettled, type Conversation, type RunState } from "../bridge/types";
import { dispatch } from "../commands/dispatcher";
import { homeOf } from "../conversation/pane";
import { pendingSelection } from "../picker/state";
import { conversationTitle, info, selectedRoot } from "../shell/data";
import { openModelPicker } from "../shell/keys";
import { announce } from "../shell/state";
import { relative } from "../shell/time";
import { Button } from "../ui/Button";
import { formatDuration, formatTokens } from "../ui/format";
import { Icon } from "../ui/icons";
import { Pill, Tag } from "../ui/labels";
import { Meter } from "../ui/meters";
import { Path } from "../ui/Path";
import { KeyValue, type KV } from "../ui/Row";
import { workData } from "../work/state";
import { budgetFacts } from "./context-facts";
import { Action, capable, copyText, Disclosure, useNow, when } from "./context-parts";
import { Frame, Loading, resourceKey, viewProps } from "./frame";
import { openPanel } from "./state";

interface Loaded {
  runtime: cap.RuntimeReport;
  skills: cap.SkillList;
  context: cap.ContextState | null;
}

const origins = { local: "Local conversation", slack: "Slack conversation", child: "Subagent", archive: "Imported history" };
const model = (provider: string, id: string, thinking?: string) => `${provider ? `${provider}/${id}` : id}${thinking ? ` · ${thinking}` : ""}`;
const finished: Record<string, string> = { completed: "Completed", failed: "Failed", cancelled: "Stopped", interrupted: "Interrupted" };

/** Status is the header line: a live run with its duration, or the last outcome and activity. */
function Status({ conversation, now }: { conversation: Conversation; now: number }) {
  const run = conversation.last_run;
  if (conversation.active || run?.status === "running") {
    const started = run?.started_at ? Date.parse(run.started_at) : NaN;
    return (
      <Pill tone="run" spinner>
        {Number.isFinite(started) ? `Working · ${formatDuration(now - started)}` : "Working"}
      </Pill>
    );
  }
  const age = relative(conversation.last_activity_at, now);
  const idle = <span class="t1">{age ? `Idle · active ${age === "now" ? "just now" : `${age} ago`}` : "Idle"}</span>;
  if (run?.status === "failed" || run?.status === "interrupted") {
    return (
      <>
        <Pill tone="err">{`Last run ${run.status}`}</Pill>
        {idle}
      </>
    );
  }
  return idle;
}

function runHint(run: RunState, now: number): string {
  if (run.status === "running") {
    const started = run.started_at ? Date.parse(run.started_at) : NaN;
    return Number.isFinite(started) ? `Working ${formatDuration(now - started)}` : "Working";
  }
  const at = when(run.finished_at);
  return `${finished[run.status] ?? run.status}${at ? ` ${at}` : ""}`;
}

export function DetailsView({ conversationId }: { conversationId: string }) {
  const { store, conversation } = viewProps(conversationId);
  const pending = pendingSelection(store, conversationId).value;
  const hasContext = capable("context");
  const [res, refresh] = useResource<Loaded>(resourceKey(store, conversationId, "details"), async () => {
    const [runtime, skills, context] = await Promise.all([
      cap.Runtime(store.profileId, conversationId),
      cap.Skills(store.profileId, conversationId),
      hasContext ? cap.Context(store.profileId, conversationId) : Promise.resolve(null),
    ]);
    return { runtime, skills, context };
  });
  useRefreshOn(store, conversationId, ["run.finished", "memory.committed"], ["context", "model"], refresh);
  const pendingKey = pending ? `${pending.provider}/${pending.model}/${pending.thinking ?? ""}` : "";
  const seen = useRef(pendingKey);
  useEffect(() => {
    if (pendingKey !== seen.current) {
      seen.current = pendingKey;
      refresh();
    }
  }, [pendingKey]);
  const live = !!conversation?.active;
  const now = useNow(live);

  const d = res.data;
  const rt = d?.runtime;
  const cwd = rt?.working_directory || conversation?.cwd || "";
  const requested = conversation?.model;
  const work = workData(store).value;
  const workKnown = capable("profile.work") && capable("profile.shells");
  const workLoaded = workKnown && work.loaded && !work.error;
  // Profile trees hold every descendant under its root: a child's own children are found by parent, across trees.
  const children = work.trees.flatMap((t) => t.agents).filter((a) => a.parent_id === conversationId && unsettled(a));
  const shells = work.shells.filter((s) => s.conversation_id === conversationId && s.running);
  const items = work.queues[conversationId];
  const steers = items?.filter((q) => q.mode === "steer").length ?? 0;
  const nextTurn = items ? items.length - steers : 0;
  const pendingInputs = items ? 0 : (conversation?.queued ?? 0);
  const parent = conversation?.parent_id ? (store.conversations.value.find((c) => c.id === conversation.parent_id) ?? store.childPath.value.find((c) => c.id === conversation.parent_id)) : undefined;
  const changeable = !!conversation?.writable && selectedRoot(store)?.id === conversationId;
  const effective = rt ? model(rt.provider, rt.model, rt.thinking) : "";
  const asked = requested?.model ? model(requested.provider, requested.model, requested.thinking) : "";
  const next = pending ? model(pending.provider, pending.model, pending.thinking) : "";
  const project = d?.skills.skills.filter((s) => s.origin === "project") ?? [];
  const profile = d?.skills.skills.filter((s) => s.origin !== "project") ?? [];
  const m = d?.context?.current_manifest;
  const facts = d?.context && !(conversation?.resident && d.context.budget.input_limit === 0) ? budgetFacts(d.context.budget, !!conversation?.resident) : null;
  const tags = (names: string[], none: string) => (names.length ? names.map((n) => <Tag key={n}>{n}</Tag>) : <span class="t1">{none}</span>);
  const origin = conversation ? (conversation.origin === "child" && parent ? `Subagent of ${conversationTitle(parent)}` : origins[conversation.origin]) : "";

  const where: KV[] = [
    ...(cwd ? [{ key: "Directory", value: <Path path={cwd} home={homeOf(cwd)} onCopied={() => announce("Working directory copied")} /> }] : []),
    ...(rt ? [{ key: "Runs on", value: <span class="t1">{`${rt.os} ${rt.architecture}`}</span> }, { key: "Execution", wrap: true, value: <span class="t1">{rt.execution}</span> }] : []),
  ];
  const models: KV[] = [
    ...(effective ? [{ key: "New run", value: <span class="t1 mono">{effective}</span> }] : []),
    ...(asked && asked !== effective ? [{ key: "Requested", value: <span class="t1 mono">{asked}</span> }] : []),
    ...(next ? [{ key: "Selected", value: <span class="t1 mono">{next}</span> }] : []),
  ];

  return (
    <Frame
      lead={<Icon name="info" size={16} />}
      heading="Conversation details"
      foot={
        <>
          {cwd && (
            <Button size="sm" onClick={() => copyText(cwd, "Working directory")}>
              Copy path
            </Button>
          )}
          <Button size="sm" variant="ghost" onClick={() => copyText(conversationId, "Conversation ID")}>
            Copy ID
          </Button>
        </>
      }
    >
      <div class="phead">
        <b class="phead-t">{conversation ? conversationTitle(conversation) : conversationId}</b>
        <div class="pline">
          {conversation && <Status conversation={conversation} now={now} />}
        </div>
        {origin && <span class="t1">{`${origin}${conversation && !conversation.writable ? " · read-only here" : ""}`}</span>}
      </div>
      <section class="sec">
        <div class="sec-h">
          <b>Where it works</b>
        </div>
        {where.length ? <KeyValue items={where} /> : <Loading error={res.error} what="details" />}
      </section>
      <section class="sec">
        <div class="sec-h">
          <b>Activity</b>
        </div>
        <div class="pacts">
          {conversation?.last_run && (
            <Action icon="activity" label={conversation.last_run.status === "running" ? "Current run" : "Last run"} hint={runHint(conversation.last_run, now)} onClick={() => openPanel({ kind: "run", conversationId, runId: conversation.last_run!.id }, true)} />
          )}
          {children.map((a) => (
            <Action key={a.id} icon="users" label={a.name} hint={a.activity || a.progress || a.status} onClick={() => openPanel({ kind: "subagent", conversationId, childId: a.id }, true)} />
          ))}
          {shells.map((s) => (
            <Action key={s.id} icon="terminal" label={s.command} hint={`shell · ${formatDuration(now - Date.parse(s.created_at))}`} onClick={() => openPanel({ kind: "shell", conversationId, shellId: s.id }, true)} />
          ))}
        </div>
        {steers > 0 && <p class="pnote">{`${steers} ${steers === 1 ? "steer is" : "steers are"} waiting to join the current run.`}</p>}
        {nextTurn > 0 && <p class="pnote">{`${nextTurn} ${nextTurn === 1 ? "message is" : "messages are"} queued for the next run.`}</p>}
        {pendingInputs > 0 && <p class="pnote">{`${pendingInputs} ${pendingInputs === 1 ? "input is" : "inputs are"} pending.`}</p>}
        {!workKnown ? (
          <p class="pnote">This daemon does not report subagents and shells.</p>
        ) : work.error ? (
          <p class="pnote err">{`Subagents and shells unavailable: ${work.error}`}</p>
        ) : !work.loaded ? (
          <p class="pnote">Loading subagents and shells…</p>
        ) : (
          workLoaded && !live && !children.length && !shells.length && <p class="pnote">Nothing is running.</p>
        )}
      </section>
      <section class="sec">
        <div class="sec-h">
          <b>Model</b>
          {changeable && (
            <Button size="sm" variant="ghost" onClick={openModelPicker}>
              Change…
            </Button>
          )}
        </div>
        {models.length ? <KeyValue items={models} /> : !d && <Loading error={res.error} what="details" />}
        {next && <p class="pnote">The new selection applies from the next run.</p>}
        {effective && <p class="pnote sm">“New run” is what a run started now would use{live ? ", not necessarily the model of the active run" : ""}.</p>}
        {asked && effective && asked !== effective && !next && <p class="pnote">A run started now uses a different model than the conversation requested.</p>}
        {facts && (
          <div class="pacts">
            <Action
              icon="layers"
              label="Context"
              hint={
                <>
                  <Meter value={facts.share} tone={facts.state === "over" ? "warn" : "accent"} label="Context used" />
                  <span class="num">{`${formatTokens(facts.used)} of ${formatTokens(facts.managed ? facts.window : facts.limit)}${facts.managed ? " window" : ""} · ${Math.round(facts.share * 100)}%`}</span>
                </>
              }
              onClick={() => openPanel({ kind: "context", conversationId }, true)}
            />
          </div>
        )}
      </section>
      {d && (
        <section class="sec pwide">
          <div class="sec-h">
            <b>A run started now loads</b>
          </div>
          <KeyValue
            items={[
              {
                key: "Instructions",
                wrap: true,
                value: d.runtime.project_instructions.length ? (
                  <span class="plist">
                    {d.runtime.project_instructions.map((p) => (
                      <Path key={p} path={p} home={homeOf(p)} onCopied={() => announce("Path copied")} />
                    ))}
                  </span>
                ) : (
                  <span class="t1">No project instruction files</span>
                ),
              },
              { key: "Project skills", wrap: true, value: tags(project.map((s) => s.name), "None") },
              { key: "Agent skills", wrap: true, value: tags(profile.map((s) => s.name), "None") },
            ]}
          />
          {d.skills.warnings.length > 0 && <p class="pnote err">{`${d.skills.warnings.length} skill ${d.skills.warnings.length === 1 ? "file was" : "files were"} not loaded; see Skills.`}</p>}
          <div class="pbtns">
            {capable("skills") && (
              <Button size="sm" variant="ghost" onClick={() => openAgent("skills")}>
                Show skills
              </Button>
            )}
            {capable("memory") && (
              <Button size="sm" variant="ghost" onClick={() => dispatch("memory", "", { profileId: store.profileId, conversationId }, info.value?.capabilities ?? [])}>
                Open memory
              </Button>
            )}
          </div>
        </section>
      )}
      {d && (
        <Disclosure label="Diagnostics">
          <KeyValue
            items={[
              { key: "Conversation", value: <span class="t1 mono">{conversationId}</span> },
              ...(conversation?.last_run ? [{ key: "Run", value: <span class="t1 mono">{conversation.last_run.id}</span> }] : []),
              ...(conversation?.parent_id ? [{ key: "Parent", value: <span class="t1 mono">{conversation.parent_id}</span> }] : []),
              { key: "Python", value: <span class="t1 mono">{d.runtime.python || "—"}</span> },
              ...(d.runtime.artifact_directory ? [{ key: "Artifacts", value: <Path path={d.runtime.artifact_directory} home={homeOf(d.runtime.artifact_directory)} onCopied={() => announce("Path copied")} /> }] : []),
              ...(m ? [{ key: conversation?.resident ? "Last step memory" : "Context memory", value: <span class="t1 mono">{m.memory_sha || "—"}</span> }, { key: "Prompt", value: <span class="t1 mono">{`v${m.prompt_version}`}</span> }] : []),
              ...(info.value ? [{ key: "Daemon", value: <span class="t1 mono">{`${info.value.daemon_instance} · pid ${info.value.pid}`}</span> }] : []),
            ]}
          />
        </Disclosure>
      )}
      {d && res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
    </Frame>
  );
}
