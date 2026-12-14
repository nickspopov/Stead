// Conversation details panel (spec §3.2): working directory, origin, model
// requested vs effective, loaded instructions, skills, memory revision and
// history count. ⌘I with nothing selected opens it.
import { useEffect, useRef } from "preact/hooks";
import { useRefreshOn, useResource } from "../agent/resource";
import * as cap from "../bridge/capabilities";
import { homeOf } from "../conversation/pane";
import { pendingSelection } from "../picker/state";
import { conversationTitle, info } from "../shell/data";
import { announce } from "../shell/state";
import { relative } from "../shell/time";
import { Button } from "../ui/Button";
import { Icon } from "../ui/icons";
import { Tag } from "../ui/labels";
import { Path } from "../ui/Path";
import { KeyValue, type KV } from "../ui/Row";
import { Frame, Loading, resourceKey, viewProps } from "./frame";

interface Loaded {
  runtime: cap.RuntimeReport;
  skills: cap.SkillList;
  context: cap.ContextState | null;
}

const origins = { local: "Local", slack: "Slack", child: "Subagent", archive: "Imported history" };
const copy = (text: string, what: string) => void navigator.clipboard?.writeText(text).then(() => announce(`${what} copied`));
const model = (provider: string, id: string) => (provider ? `${provider}/${id}` : id);

export function DetailsView({ conversationId }: { conversationId: string }) {
  const { store, conversation } = viewProps(conversationId);
  const pending = pendingSelection(store, conversationId).value;
  const hasContext = (info.value?.capabilities ?? []).includes("context");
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

  const d = res.data;
  const rt = d?.runtime;
  const cwd = rt?.working_directory || conversation?.cwd || "";
  const requested = conversation?.model;
  const project = d?.skills.skills.filter((s) => s.origin === "project") ?? [];
  const profile = d?.skills.skills.filter((s) => s.origin !== "project") ?? [];
  const m = d?.context?.current_manifest;
  const tags = (names: string[], none: string) => (names.length ? names.map((n) => <Tag key={n}>{n}</Tag>) : <span class="t1">{none}</span>);
  const facts: KV[] = [
    ...(cwd
      ? [
          {
            key: "Directory",
            value: <Path path={cwd} home={homeOf(cwd)} onCopied={() => announce("Working directory copied")} />,
          },
        ]
      : []),
    { key: "Origin", value: conversation ? origins[conversation.origin] : "—" },
    ...(requested?.model ? [{ key: "Requested", value: <span class="t1 mono">{`${model(requested.provider, requested.model)}${requested.thinking ? ` · ${requested.thinking}` : ""}`}</span> }] : []),
    ...(rt ? [{ key: "Effective", value: <span class="t1 mono">{`${model(rt.provider, rt.model)}${rt.thinking ? ` · ${rt.thinking}` : ""}`}</span> }] : []),
    ...(pending ? [{ key: "Next run", value: <span class="t1 mono">{`${model(pending.provider, pending.model)}${pending.thinking ? ` · ${pending.thinking}` : ""}`}</span> }] : []),
    ...(conversation?.last_activity_at ? [{ key: "Active", value: <span class="num">{relative(conversation.last_activity_at)}</span> }] : []),
  ];
  return (
    <Frame
      lead={<Icon name="info" size={16} />}
      heading="Conversation details"
      foot={
        <>
          {cwd && (
            <Button size="sm" onClick={() => copy(cwd, "Working directory")}>
              Copy path
            </Button>
          )}
          <Button size="sm" variant="ghost" onClick={() => copy(conversationId, "Conversation id")}>
            Copy id
          </Button>
        </>
      }
    >
      <div class="pstate">
        <span class="t1">{conversation ? conversationTitle(conversation) : conversationId}</span>
      </div>
      <section class="sec">
        <KeyValue items={facts} />
      </section>
      {!d ? (
        <Loading error={res.error} what="details" />
      ) : (
        <>
          <section class="sec">
            <div class="sec-h">
              <b>Loaded</b>
              <span class="time">for the next run</span>
            </div>
            <KeyValue
              items={[
                {
                  key: "Instructions",
                  wrap: true,
                  value: rt!.project_instructions.length ? rt!.project_instructions.map((p) => <Path key={p} path={p} home={homeOf(p)} tail={1} />) : <span class="t1">None</span>,
                },
                { key: "Project", wrap: true, value: tags(project.map((s) => s.name), "No project skills") },
                { key: "Profile", wrap: true, value: tags(profile.map((s) => s.name), "None") },
              ]}
            />
          </section>
          {m && (
            <section class="sec">
              <KeyValue
                items={[
                  { key: "Memory", value: <span class="t1 mono">{m.memory_sha.slice(0, 7)}</span> },
                  { key: "History", value: <span class="t1 num">{`${m.history_count} messages`}</span> },
                ]}
              />
            </section>
          )}
          {res.error && <p class="pnote err">Refresh failed: {res.error}</p>}
        </>
      )}
    </Frame>
  );
}
