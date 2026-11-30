// Shell panel (spec §3.2): command, state, exit code, directory and the live
// tail. There is no shell stop route; a running shell stops with its run (⌘.).
import { useRefreshOn, useResource } from "../agent/resource";
import type { Shell, ShellList } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { homeOf } from "../conversation/pane";
import { announce } from "../shell/state";
import { hhmm } from "../shell/time";
import { formatDuration } from "../ui/format";
import { Icon } from "../ui/icons";
import { Pill } from "../ui/labels";
import { Path } from "../ui/Path";
import { KeyValue, type KV } from "../ui/Row";
import { ShellTailView } from "../work/tail";
import { Frame, Loading, resourceKey, viewProps } from "./frame";

function state(s: Shell): { tone: "run" | "ok" | "warn" | "err"; text: string } {
  if (s.running) {
    return { tone: "run", text: `Running ${formatDuration(Date.now() - Date.parse(s.created_at))}` };
  }
  if (s.exit_code === 0) {
    return { tone: "ok", text: "Exited 0" };
  }
  return s.exit_code === null ? { tone: "warn", text: s.status } : { tone: "err", text: `Exited ${s.exit_code}` };
}

export function ShellView({ conversationId, shellId }: { conversationId: string; shellId: string }) {
  const { store } = viewProps(conversationId);
  const [res, refresh] = useResource<ShellList>(resourceKey(store, conversationId, "shells"), () => bridge.Shells(store.profileId, conversationId));
  useRefreshOn(store, conversationId, ["shell.changed", "run.finished"], ["shells"], refresh);
  const shell = res.data?.shells.find((s) => s.id === shellId);
  if (!shell) {
    return <Frame heading="Shell">{res.data ? <p class="pnote">This shell is no longer listed.</p> : <Loading error={res.error} what="shell" />}</Frame>;
  }
  const st = state(shell);
  const ended = shell.finished_at ? Date.parse(shell.finished_at) : null;
  const facts: KV[] = [
    { key: "Command", value: <span class="t1 mono">{shell.command}</span> },
    { key: "Directory", value: <Path path={shell.cwd} home={homeOf(shell.cwd)} onCopied={() => announce("Directory copied")} /> },
    { key: "Started", value: <span class="num">{hhmm(Date.parse(shell.created_at))}</span> },
    ...(ended ? [{ key: "Took", value: <span class="num">{formatDuration(ended - Date.parse(shell.created_at))}</span> }] : []),
    { key: "Process", value: <span class="num">pid {shell.pid}{shell.persistent ? " · persistent" : ""}</span> },
  ];
  return (
    <Frame lead={<Icon name="terminal" size={16} />} heading={shell.command}>
      <div class="pstate">
        <Pill tone={st.tone} spinner={shell.running}>
          {st.text}
        </Pill>
        {shell.error && <span class="t1">{shell.error}</span>}
      </div>
      <section class="sec">
        <KeyValue items={facts} />
      </section>
      <section class="sec">
        <div class="sec-h">
          <b>Output</b>
        </div>
        <ShellTailView profileId={store.profileId} shell={shell} />
      </section>
    </Frame>
  );
}
