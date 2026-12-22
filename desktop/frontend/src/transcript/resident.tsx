// The Resident's chat (spec: Resident chat contract): only communication. Direct
// inputs, the finals the host selected for them, and explicit messages and
// reactions, each labelled with its audience and the delivery state the daemon
// reports. Everything else (steps, host events, silent runs, unsent finals) is the
// ordinary transcript behind the Activity switch. A quote opens its original in
// Chat itself (resident-chat.ts jumps); a final or message can be replied to.

import { useEffect, useLayoutEffect } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import type { ChatItem, ChatQuote, ReplyMark, Source } from "../bridge/types";
import { excerpt, replyRequest } from "../composer/reply";
import type { ConversationProps } from "../shell/slots";
import { pageVisible } from "../shell/state";
import { markShown } from "../state/attention";
import { profiles, targets } from "../state/profile";
import { load, transcript } from "../state/transcript";
import { Badge, Button, Icon, IconButton, Mark, Segmented, type Tone } from "../ui";
import { Markdown, Time } from "./body";
import { ReminderCard } from "../reminders";
import { at as timeOf, cardKey, interleave, startOfDay, type FeedRow } from "../reminders/feed";
import { DayDivider, hhmm, LoadEarlier } from "./markers";
import { PendingMessages } from "./pending";
import { reading, readingKey, sourceJump } from "./reading";
import { Attachments, media } from "./step";
import {
  cancelChatJump, chatBack, chatStore, chatViewKey, jumpChat, leaveChatJumps, loadEarlierChat, loadNewerChat, loadOlderChat, refreshChat, type ChatStore,
} from "./resident-chat";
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

/**
 * Audience is the Slack badge and the transport state; a local reply is shown at commit and needs neither.
 * A Slack reaction without a reported state shows it as unknown, as its chip does.
 */
function Audience({ item }: { item: ChatItem }) {
  if (item.audience !== "slack") return null;
  const d = item.kind === "reaction" ? pending(item) ?? deliveries.delivered : item.delivery ? deliveries[item.delivery] : undefined;
  return (
    <>
      <Badge>Slack</Badge>
      {d && <Badge tone={d[1]}>{d[0]}</Badge>}
    </>
  );
}

/** glyph is a reaction as shown: the Unicode emoji the route resolved, else its stored name. */
const glyph = (r: ChatItem) => r.emoji ?? `:${r.text?.text ?? ""}:`;

/** pending is the delivery state of a Slack reaction not known to be delivered; a missing one is unknown. */
function pending(r: ChatItem): [string, Tone] | undefined {
  if (r.audience !== "slack" || r.delivery === "delivered") return undefined;
  return deliveries[r.delivery ?? "unknown"] ?? deliveries.unknown;
}

/** Chips are the reactions on an input, one per emoji; a Slack reaction not yet delivered shows its state. */
function Chips({ reactions }: { reactions?: ChatItem[] }) {
  if (!reactions) return null;
  const groups = new Map<string, ChatItem[]>();
  for (const r of reactions) groups.set(glyph(r), [...(groups.get(glyph(r)) ?? []), r]);
  return (
    <div class="chat-chips">
      {[...groups].map(([g, rs]) => {
        const states = new Set(rs.filter((r) => r.audience === "slack").map((r) => `Slack · ${pending(r)?.[0] ?? "Delivered"}`));
        const label = [rs.length > 1 ? `${rs.length} reactions ${g}` : `Reaction ${g}`, [...states].join("; ")].filter(Boolean).join(" · ");
        const open = new Map(rs.map(pending).filter((p) => p !== undefined));
        return (
          <span key={g} class="chat-chip" role="img" aria-label={label} title={label}>
            <span class="chat-glyph">{g}</span>
            {rs.length > 1 && <span class="num">{rs.length}</span>}
            {[...open].map(([state, tone]) => (
              <Badge key={state} tone={tone}>
                {state}
              </Badge>
            ))}
          </span>
        );
      })}
    </div>
  );
}

/** Quote shows the item an item answers or replies to; a click opens it in Chat. */
function Quote({ chat, quote, agentName }: { chat: ChatStore; quote: ChatQuote; agentName: string }) {
  if (quote.missing) {
    return <p class="chat-note">In reply to an earlier message</p>;
  }
  return (
    <>
      <button type="button" class="chat-quote" onClick={() => void jumpChat(chat, quote.key)}>
        <span class="chat-quote-who">{quote.author === "owner" ? "You" : quote.author === "peer" ? "Peer" : agentName}</span>
        <span class="chat-quote-text">{quote.text || "Attachment"}</span>
      </button>
      {chat.notInChat.value === quote.key && (
        <p class="chat-note" role="status">
          Original is not in Chat
        </p>
      )}
    </>
  );
}

/** answered is the quote of the input a final or message answers, unless that input is right above it. */
function answered(item: ChatItem, items: readonly ChatItem[], at: number): ChatQuote | undefined {
  const above = items.slice(0, at).filter((i) => i.kind === "input").at(-1);
  return item.quote && above?.key !== item.quote.key ? item.quote : undefined;
}

function Cut({ item }: { item: ChatItem }) {
  return item.text?.truncated ? <p class="chat-note">Shortened here · the full text is in Activity</p> : null;
}

interface RowProps {
  chat: ChatStore;
  item: ChatItem;
  items: readonly ChatItem[];
  at: number;
  agentName: string;
  /** Finals and messages offer Reply. */
  replies: boolean;
  reactions?: ChatItem[];
}

function ChatRow({ chat, item, items, at, agentName, replies, reactions }: RowProps) {
  const { profileId, conversationId } = chat;
  const text = item.text?.text ?? "";
  const files = <Attachments items={item.attachments} profileId={profileId} conversationId={conversationId} messageId={item.message_id} />;
  const Artifacts = media.Artifacts;
  let body;
  if (item.kind === "input") {
    const superseded = item.outcome === "running" && item.run_id &&
      items.slice(at + 1).some((next) => next.kind === "input" && next.run_id === item.run_id);
    const outcome = superseded ? undefined : outcomes[item.outcome ?? ""];
    body = (
      <div class="owner">
        {item.quote && <Quote chat={chat} quote={item.quote} agentName={agentName} />}
        {text && (
          <div class="bubble">
            <Markdown text={text} breaks />
            <Cut item={item} />
          </div>
        )}
        {files}
        <Chips reactions={reactions} />
        <span class="cap">
          <Time iso={item.created_at} prefix={inputPrefix(item.source)} />
          {outcome && <span class="chat-outcome">{` · ${outcome}`}</span>}
        </span>
      </div>
    );
  } else if (item.kind === "reaction") {
    body = (
      <div class="event chat-reaction">
        <span class="t1">{`Reacted ${glyph(item)}${item.target_message_id ? " to an earlier message" : ""}`}</span>
        <Audience item={item} />
        {item.created_at && <span class="num">· {hhmm(item.created_at)}</span>}
      </div>
    );
  } else {
    const quote = answered(item, items, at);
    const reply = () => (replyRequest.value = { profileId, conversationId, reply: { key: item.key, text: excerpt(text), audience: item.audience } });
    body = (
      <div class="agent-msg">
        <div class="msg-head">
          <Mark size={16} />
          <b class="t1">{agentName}</b>
          <Time iso={item.created_at} />
          <Audience item={item} />
          {replies && <IconButton icon="reply" dense class="chat-reply" label="Reply" onClick={reply} />}
        </div>
        {quote && <Quote chat={chat} quote={quote} agentName={agentName} />}
        <Markdown text={text} />
        <Cut item={item} />
        {files}
        {Artifacts && !!item.artifacts?.length && <Artifacts profileId={profileId} artifacts={item.artifacts} />}
      </div>
    );
  }
  return (
    <div class="item" data-key={item.key} data-kind={item.kind} data-hit={chat.hit.value === item.key || undefined}>
      {body}
    </div>
  );
}

/** onInputs groups the reactions whose target input is loaded; the others keep a row of their own. */
function onInputs(items: readonly ChatItem[]): Map<number, ChatItem[]> {
  const out = new Map<number, ChatItem[]>();
  for (const i of items) if (i.kind === "input" && i.message_id) out.set(i.message_id, []);
  for (const i of items) if (i.kind === "reaction" && i.target_message_id) out.get(i.target_message_id)?.push(i);
  for (const [id, rs] of out) if (!rs.length) out.delete(id);
  return out;
}

function ChatList({ chat, agentName, replies, store, conversation }: { chat: ChatStore; agentName: string; replies: boolean } & ConversationProps) {
  const detached = chat.detached.value;
  const items = detached?.items ?? chat.items.value;
  const reactions = onInputs(items);
  let day = "";
  const rows = items.flatMap((item, at): FeedRow[] => {
    if (item.kind === "reaction" && reactions.has(item.target_message_id ?? 0)) return [];
    const d = item.created_at ? new Date(item.created_at).toDateString() : day;
    const divider = d !== day && item.created_at ? <DayDivider key={`day:${d}`} iso={item.created_at} /> : null;
    day = d;
    const row = (
      <ChatRow
        key={item.key}
        chat={chat}
        item={item}
        items={items}
        at={at}
        agentName={agentName}
        replies={replies && (item.kind === "final" || item.kind === "message")}
        reactions={reactions.get(item.message_id ?? 0)}
      />
    );
    return [...(divider ? [{ at: startOfDay(item.created_at!), node: divider }] : []), { at: timeOf(item.created_at), node: row }];
  });
  return (
    <div class="transcript" aria-live="off">
      {(detached ? detached.olderMore : chat.olderMore.value) && <LoadEarlier onLoad={() => void (detached ? loadOlderChat(chat) : loadEarlierChat(chat))} />}
      {chat.loaded.value && !items.length && (
        <div class="event" role="note">
          <span class="t1">No messages yet</span>
        </div>
      )}
      {/* A window around a quoted original is not the feed: its reminders are behind the button by the composer. */}
      {interleave(rows, detached ? undefined : conversation.reminders, (r) => <ReminderCard key={cardKey(r)} store={store} conversation={conversation} reminder={r} />)}
      {detached?.newerMore && (
        <div class="load-earlier">
          <Button variant="ghost" size="sm" onClick={() => void loadNewerChat(chat)}>
            Load later
          </Button>
        </div>
      )}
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
    return () => cancelChatJump(chat);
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
  useEffect(() => {
    const back = (e: KeyboardEvent) => {
      const t = e.target;
      if (e.key !== "Escape" || e.defaultPrevented || !chat.jumps.value.length || (t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName)))) return;
      e.preventDefault();
      chatBack(chat);
    };
    document.addEventListener("keydown", back);
    return () => document.removeEventListener("keydown", back);
  }, [chat]);
  const items = chat.items.value;
  const detached = chat.detached.value;
  // The main window on screen has seen what its newest page says is known, and every local reply in it; a detached window sees nothing.
  const listed = chat.localReply.value;
  const shown = localMark(items);
  const mark = { message_id: Math.max(shown.message_id, listed?.message_id ?? 0), action_seq: Math.max(shown.action_seq, listed?.action_seq ?? 0) };
  const looking = pageVisible.value;
  useEffect(() => {
    if (looking && !detached && listed) markShown(store.profileId, conversation.id, mark);
  }, [chat, looking, detached, listed, mark.message_id, mark.action_seq]);
  r.view = {
    newest: Math.max(0, ...items.map((i) => i.message_id ?? 0)),
    runRows: new Map(),
    loaded: chat.loaded.value,
    oldest: 0,
    olderMore: detached ? detached.olderMore : chat.olderMore.value,
    loadEarlier: () => !chat.error.value && (detached ? detached.olderMore && void loadOlderChat(chat) : chat.olderMore.value && void loadEarlierChat(chat)),
    latest: () => {
      leaveChatJumps(chat);
      r.follow();
    },
  };
  const jumps = chat.jumps.value;
  // After the rows render, also on a Back within the same window.
  useLayoutEffect(() => r.sync(), [items, detached, jumps, conversation.reminders]);
  const agentName = profiles.value.find((p) => p.id === store.profileId)?.name ?? "Stead";
  return (
    <div class="transcript-host">
      <ChatList store={store} conversation={conversation} chat={chat} agentName={agentName} replies={conversation.resident?.mode === "on"} />
      <PendingMessages profileId={store.profileId} conversation={conversation} />
    </div>
  );
}

/** viewKey is where a view's scroll position is saved: Chat keeps the conversation's key (its jump key during jumps), Activity its own. */
function viewKey(profileId: string, conversationId: string, view: ResidentView): string {
  return view === "chat" ? chatViewKey(chatStore(profileId, conversationId)) : `${readingKey(profileId, conversationId)}#activity`;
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
  const chat = chatStore(profileId, id);
  return (
    <>
      <div class="chat-mode" data-sticky>
        {view === "chat" && chat.jumps.value.length > 0 && (
          <button type="button" class="chat-back" data-probe="chat-back" onClick={() => chatBack(chat)}>
            <Icon name="chevronLeft" size={14} />
            Back
          </button>
        )}
        {view === "chat" && (
          <IconButton icon="refresh" label="Refresh chat and delivery states" dense onClick={() => void refreshChat(chat)} />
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
