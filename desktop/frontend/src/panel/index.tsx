// Side panel (spec §3.2): the clicked object of the conversation, a back stack,
// no tabs. Closed by default; Esc closes it and returns focus to the trigger.
import "../ui/panel.css";
import type { JSX } from "preact";
import { useEffect, useLayoutEffect, useRef } from "preact/hooks";
import { leave } from "../ui/leave";
import { BoardPanelView } from "../board";
import { ContextView } from "./context";
import { DetailsView } from "./details";
import { RunView } from "./run";
import { ShellView } from "./shell";
import { closePanel, panelStack, type PanelTarget } from "./state";
import { StepView } from "./step";
import { SubagentView } from "./subagent";
import { VoiceCallsView, VoiceCallView } from "../voice/history";

const labels: Record<PanelTarget["kind"], string> = { subagent: "Subagent", shell: "Shell", run: "Run", step: "Step", context: "Context", details: "Conversation details", board: "Board", voice: "Voice calls" };

function View({ target }: { target: PanelTarget }) {
  switch (target.kind) {
    case "subagent":
      return <SubagentView conversationId={target.conversationId} childId={target.childId} />;
    case "shell":
      return <ShellView conversationId={target.conversationId} shellId={target.shellId} />;
    case "run":
      return <RunView conversationId={target.conversationId} runId={target.runId} />;
    case "step":
      return <StepView conversationId={target.conversationId} messageId={target.messageId} />;
    case "context":
      return <ContextView conversationId={target.conversationId} />;
    case "details":
      return <DetailsView conversationId={target.conversationId} />;
    case "board":
      return <BoardPanelView conversationId={target.conversationId} />;
    case "voice":
      return target.callId ? <VoiceCallView conversationId={target.conversationId} callId={target.callId} /> : <VoiceCallsView conversationId={target.conversationId} />;
  }
}

const keyOf = (t: PanelTarget) => Object.values(t).join("/");

export function SidePanel(props: { overlay: boolean }): JSX.Element | null {
  const top = panelStack.value.at(-1);
  const ref = useRef<HTMLElement>(null);
  const open = !!top;
  useEffect(() => {
    if (open && !ref.current?.contains(document.activeElement)) {
      // Without preventScroll the reveal scrolls the window toward the panel while its enter animation still offsets it.
      ref.current?.focus({ preventScroll: true });
    }
  }, [open]);
  // A layout cleanup: it runs while the panel is still in the document, so the exit copy can be taken.
  useLayoutEffect(() => {
    const el = ref.current;
    return () => leave(el);
  }, [open]);
  if (!top) {
    return null;
  }
  return (
    <aside
      ref={ref}
      class="panel"
      tabIndex={-1}
      data-overlay={props.overlay ? "1" : undefined}
      data-kind={top.kind}
      aria-label={labels[top.kind]}
      onKeyDown={(e) => {
        if (e.key === "Escape" && !e.defaultPrevented) {
          e.preventDefault();
          closePanel();
        }
      }}
    >
      <View key={keyOf(top)} target={top} />
    </aside>
  );
}
