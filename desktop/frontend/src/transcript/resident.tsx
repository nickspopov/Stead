// The Resident's chat (spec: Resident chat contract): only communication. Direct
// inputs, the finals the host selected for them, and explicit messages and
// reactions, each labelled with its audience and the delivery state the daemon
// reports. Everything else (steps, host events, silent runs, unsent finals) is the
// ordinary transcript behind the Activity switch.

import { useEffect, useLayoutEffect } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import type { ChatItem, Source } from "../bridge/types";
import type { ConversationProps } from "../shell/slots";
import { seenResident, type ReplyMark } from "../state/attention";
import { profiles, targets } from "../state/profile";
import { load, transcript } from "../state/transcript";
import { Badge, IconButton, Mark, Segmented, type Tone } from "../ui";
import { firstLine, Markdown, Time } from "./body";
import { DayDivider, hhmm, LoadEarlier } from "./markers";
import { PendingMessages } from "./pending";
import { reading, readingKey, sourceJump } from "./reading";
import { chatStore, loadEarlierChat, refreshChat, type ChatStore } from "./resident-chat";
import { residentView, setResidentView, type ResidentView } from "./resident-mode";
import { Transcript } from "./rows";
import "../ui/resident.css";

const outcomes: Record<string, string> = {
  running: "Working…",
  failed: "Failed",
  cancelled: "Cancelled",
  interrupted: "Interrupted",
  silent: "No reply",
  unsent: "Reply not sent",
};

const deliveries: Record<string, [string, Tone]> = {
  queued: ["Queued", "neutral"],
  sending: ["Sending", "neutral"],
  delivered: ["Delivered", "ok"],
  unknown: ["Delivery unknown", "warn"],
  rejected: ["Rejected", "err"],
  cancelled: ["Cancelled", "warn"],
  not_queued: ["Not queued", "err"],
};

/** localMark is the newest local reply among the items: the part of the watermark this view shows. */
export function localMark(items: readonly ChatItem[]): ReplyMark {
  const mark = { message_id: 0, action_seq: 0 };
  for (const i of items) {
    if (i.audience !== "local") continue;
    if (i.kind === "final") mark.message_id = Math.max(mark.message_id, i.message_id ?? 0);
    if (i.kind === "message" || i.kind === "reaction") mark.action_seq = Math.max(mark.action_seq, i.action_seq ?? 0);
  }
  return mark;
}

function inputPrefix(s?: Source): string {
  const via = s?.via === "slack" ? "via Slack · " : s?.via === "voice" ? "Voice · " : "";
  return s && s.kind !== "owner" ? `${s.name || "Peer"} · ${via}` : via;
}

/** Audience is the Slack badge and the transport state; a local reply is shown at commit and needs neither. */
function Audience({ item }: { item: ChatItem }) {
  if (item.audience !== "slack") return null;
  const d = item.delivery ? deliveries[item.delivery] : undefined;
  return (
    <>
      <Badge>Slack</Badge>
      {d && <Badge tone={d[1]}>{d[0]}</Badge>}
    </>
  );
}

/** Reference names the input a reply answers when it is not the input right above it. */
function Reference({ item, items, at }: { item: ChatItem; items: readonly ChatItem[]; at: number }) {
  const target = item.target_message_id;
  if (!target) return null;
  const above = items.slice(0, at).filter((i) => i.kind === "input").at(-1);
  if (above?.message_id === target) return null;
  const input = items.find((i) => i.kind === "input" && i.message_id === target);
  const line = firstLine(input?.text?.text ?? "");
  return <p class="chat-note">{line ? `In reply to “${line.length > 60 ? line.slice(0, 60) + "…" : line}”` : "In reply to an earlier message"}</p>;
}

function Cut({ item }: { item: ChatItem }) {
  return item.text?.truncated ? <p class="chat-note">Shortened here · the full text is in Activity</p> : null;
}

function ChatRow({ item, items, at, agentName }: { item: ChatItem; items: readonly ChatItem[]; at: number; agentName: string }) {
  const text = item.text?.text ?? "";
  let body;
  if (item.kind === "input") {
    const outcome = outcomes[item.outcome ?? ""];
    body = (
      <div class="owner">
        <div class="bubble">
          <Markdown text={text} breaks />
          <Cut item={item} />
        </div>
        <span class="cap">
          <Time iso={item.created_at} prefix={inputPrefix(item.source)} />
          {outcome && <span class="chat-outcome">{` · ${outcome}`}</span>}
        </span>
      </div>
    );
  } else if (item.kind === "reaction") {
    body = (
      <div class="event chat-reaction">
        <span class="t1">Reacted :{text}:</span>
        <Audience item={item} />
        {item.created_at && <span class="num">· {hhmm(item.created_at)}</span>}
      </div>
    );
  } else {
    body = (
      <div class="agent-msg">
        <div class="msg-head">
          <Mark size={16} />
          <b class="t1">{agentName}</b>
          <Time iso={item.created_at} />
          <Audience item={item} />
        </div>
        <Reference item={item} items={items} at={at} />
        <Markdown text={text} />
        <Cut item={item} />
      </div>
    );
  }
  return (
    <div class="item" data-key={item.key} data-kind={item.kind}>
      {item.kind === "reaction" && <Reference item={item} items={items} at={at} />}
      {body}
    </div>
  );
}

function ChatList({ chat, agentName }: { chat: ChatStore; agentName: string }) {
  const items = chat.items.value;
  let day = "";
  return (
    <div class="transcript" aria-live="off">
      {chat.olderMore.value && <LoadEarlier onLoad={() => void loadEarlierChat(chat)} />}
      {chat.loaded.value && !items.length && (
        <div class="event" role="note">
          <span class="t1">No messages yet</span>
        </div>
      )}
      {items.flatMap((item, at) => {
        const d = item.created_at ? new Date(item.created_at).toDateString() : day;
        const divider = d !== day && item.created_at ? <DayDivider key={`day:${d}`} iso={item.created_at} /> : null;
        day = d;
        return [divider, <ChatRow key={item.key} item={item} items={items} at={at} agentName={agentName} />];
      })}
      {chat.error.value && <p class="error transcript-error">{chat.error.value}</p>}
    </div>
  );
}

/** ChatView is the Resident's chat; it marks local replies seen only once they are rendered. */
function ChatView({ store, conversation }: ConversationProps) {
  const chat = chatStore(store.profileId, conversation.id);
  const raw = transcript(store.profileId, conversation.id);
  const r = reading(readingKey(store.profileId, conversation.id));
  useEffect(() => {
    void refreshChat(chat);
    // Pending composer bubbles reconcile against the ordinary rows.
    if (!raw.loaded.value) void load(raw);
  }, [chat]);
  useEffect(
    () =>
      onUpdate((envelope) => {
        if (!targets(store, envelope)) return;
        const event = envelope.event;
        if (envelope.state === "connected" || event?.kind === "resync") {
          void refreshChat(chat);
          return;
        }
        if (!event || event.conversation_id !== conversation.id) return;
        const user = event.kind === "message.appended" && (event.payload as { role?: string }).role === "user";
        if (user || event.kind === "resident.reply" || event.kind === "run.finished") void refreshChat(chat);
      }),
    [store, chat],
  );
  const items = chat.items.value;
  // The chat on screen has seen what its newest page says is known, and every local reply it rendered.
  const listed = chat.localReply.value;
  const shown = localMark(items);
  const mark = { message_id: Math.max(shown.message_id, listed?.message_id ?? 0), action_seq: Math.max(shown.action_seq, listed?.action_seq ?? 0) };
  useEffect(() => {
    if (listed && (mark.message_id || mark.action_seq)) seenResident(store.profileId, conversation.id, mark);
  }, [chat, listed, mark.message_id, mark.action_seq]);
  r.view = {
    newest: Math.max(0, ...items.map((i) => i.message_id ?? 0)),
    runRows: new Map(),
    loaded: chat.loaded.value,
    oldest: 0,
    olderMore: chat.olderMore.value,
    loadEarlier: () => chat.olderMore.value && !chat.error.value && void loadEarlierChat(chat),
  };
  useLayoutEffect(() => r.sync(), [items]);
  const agentName = profiles.value.find((p) => p.id === store.profileId)?.name ?? "Stead";
  return (
    <div class="transcript-host">
      <ChatList chat={chat} agentName={agentName} />
      <PendingMessages profileId={store.profileId} conversation={conversation} />
    </div>
  );
}

/** viewKey is where a view's scroll position is saved: Chat keeps the conversation's key, Activity its own. */
function viewKey(profileId: string, conversationId: string, view: ResidentView): string {
  const key = readingKey(profileId, conversationId);
  return view === "chat" ? key : `${key}#activity`;
}

/** ResidentChat is the transcript slot of a Resident: Chat by default, the ordinary transcript under Activity. */
export function ResidentChat(props: ConversationProps) {
  const { profileId } = props.store;
  const id = props.conversation.id;
  const r = reading(readingKey(profileId, id));
  const jumping = sourceJump.value === r;
  const view = jumping ? "activity" : residentView(profileId, id);
  // Before the view's rows mount, so their first sync restores this view's position.
  r.persistAs(viewKey(profileId, id, view));
  useLayoutEffect(() => {
    if (jumping) setResidentView(profileId, id, "activity");
  }, [jumping]);
  return (
    <>
      <div class="chat-mode" data-sticky>
        {view === "chat" && (
          <IconButton icon="refresh" label="Refresh chat and delivery states" dense onClick={() => void refreshChat(chatStore(profileId, id))} />
        )}
        <Segmented<ResidentView>
          label="Resident view"
          options={[
            { value: "chat", label: "Chat" },
            { value: "activity", label: "Activity" },
          ]}
          value={view}
          onChange={(v) => setResidentView(profileId, id, v)}
        />
      </div>
      {view === "chat" ? <ChatView {...props} /> : <Transcript {...props} />}
    </>
  );
}
