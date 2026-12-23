// Pending owner messages at the transcript tail (composer/outbox.ts): sent but
// not yet in history, queued behind the running run, or failed. Each looks like
// the owner bubble it will become, dimmed, with a marker and its actions.

import { useEffect } from "preact/hooks";
import type { Conversation } from "../bridge/types";
import { runActive } from "../composer/live";
import { actions, bubbles, inHistory, outboxKey, put, reconcile, sentFor, type Bubble } from "../composer/outbox";
import { conversationTitle } from "../shell/data";
import { profileStore } from "../state/profile";
import { transcript } from "../state/transcript";
import { GoalMark } from "../goal/mark";
import { Button, IconButton } from "../ui";
import { openQueueCancel } from "../work/cancel-queued";
import { workData } from "../work/state";

function marker(b: Bubble): string {
  switch (b.state) {
    case "sending":
      return "Sending…";
    case "queued":
      return b.mode === "steer" ? "Steer queued" : "Queued";
    case "unknown":
      return b.error ? `Not confirmed: ${b.error}` : "Not confirmed";
    case "failed":
      return `Not sent: ${b.error || "rejected"}`;
  }
}

export function PendingMessages({ profileId, conversation }: { profileId: string; conversation: Conversation }) {
  const key = outboxKey(profileId, conversation.id);
  const list = sentFor(key);
  const { items: rows, olderMore } = transcript(profileId, conversation.id);
  const items = rows.value;
  const queue = workData(profileStore(profileId)).value.queues[conversation.id] ?? [];
  const running = runActive(profileId, conversation);
  const history = inHistory(items);
  const { pending } = reconcile(list, history, queue, running);
  useEffect(() => {
    const current = sentFor(key);
    const next = reconcile(current, history, queue, running);
    if (next.pending !== current) {
      put(key, next.pending);
    }
    const act = actions.get(key);
    next.confirmed.forEach((s) => act?.confirmed(s));
    next.verify.forEach((s) => act?.verify(s));
  });
  // The row of a message admitted earlier, whose work runs, is most likely among the older rows; its record stays until the row or the end of the work.
  const shown = bubbles(pending, queue, history).filter((b) => !(olderMore.value && b.state === "sending" && b.sent?.state === "accepted" && b.sent.begun));
  if (!shown.length) {
    return null;
  }
  // Asked at the click: the composer binds them after this view is drawn, and again when the Resident's epoch changes.
  const act = () => actions.get(key);
  return (
    <div class="pending-msgs" data-probe="pending-messages">
      {shown.map((b) => (
        <div key={b.key} class="item pending" data-pending={b.state}>
          <div class="owner">
          {b.replyTo && <span class="chat-quote">{b.replyTo.text || "Attachment"}</span>}
          <div class="bubble">{b.text || "Attachments"}</div>
          <span class="cap pending-cap" role="status">
            {b.goal && <GoalMark />}
            <span class={b.state === "failed" ? "err" : b.state === "unknown" ? "warn" : ""}>{marker(b)}</span>
            {b.state === "queued" && b.item && (
              <IconButton icon="x" dense label="Cancel queued input…" onClick={() => openQueueCancel(profileId, conversation.id, conversationTitle(conversation, profileId), [b.item!])} />
            )}
            {b.state === "unknown" && b.sent && (
              <>
                <Button variant="ghost" size="sm" onClick={() => act()?.check(b.sent!)}>
                  Check status
                </Button>
                <Button variant="ghost" size="sm" tip="The same request id will not run twice" onClick={() => act()?.retry(b.sent!)}>
                  Send again
                </Button>
                <IconButton icon="x" dense label="Dismiss — the message may still run" onClick={() => act()?.dismiss(b.sent!)} />
              </>
            )}
            {b.state === "failed" && b.sent && (
              <>
                <Button variant="ghost" size="sm" onClick={() => act()?.retry(b.sent!)}>
                  Retry
                </Button>
                <Button variant="ghost" size="sm" onClick={() => act()?.edit(b.sent!)}>
                  Edit
                </Button>
                <IconButton icon="x" dense label="Remove" onClick={() => act()?.dismiss(b.sent!)} />
              </>
            )}
          </span>
          </div>
        </div>
      ))}
    </div>
  );
}
