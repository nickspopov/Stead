// Wiring of background work: the stop / cancel-queued commands (⌘. is in
// shell/keys.ts) and the work refresh. The Now page renders the data. The
// entry calls installWork() once.

import { onUpdate } from "../bridge/events";
import { register } from "../commands/dispatcher";
import { announce, section } from "../shell/state";
import { openStop } from "../stop/sheet";
import { openQueueCancelFresh } from "./cancel-queued";
import { watchWork, workEnvelope } from "./state";
import "../ui/work.css";

/** installWork registers the commands and subscriptions; returns the uninstall function. */
export function installWork(): () => void {
  const off = [
    register({
      id: "stop",
      title: "Stop current run",
      capability: "conversation.stop",
      shortcut: "⌘.",
      run: (_args, ctx) => {
        if (!ctx.conversationId) {
          announce("Open a conversation to stop its run.");
          return;
        }
        section.value = "conversations";
        openStop(ctx.profileId, ctx.conversationId);
      },
    }),
    register({
      id: "cancel-queued",
      title: "Cancel queued input…",
      capability: "queue.cancel",
      run: (_args, ctx) => {
        if (!ctx.conversationId) {
          announce("Open a conversation to cancel its queued input.");
          return;
        }
        section.value = "conversations";
        void openQueueCancelFresh(ctx.profileId, ctx.conversationId);
      },
    }),
    onUpdate(workEnvelope),
    watchWork(),
  ];
  return () => off.forEach((f) => f());
}
