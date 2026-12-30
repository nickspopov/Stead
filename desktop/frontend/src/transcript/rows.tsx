// Transcript rows (spec §5.1–5.2): level-1 words (owner bubbles, agent
// prose, subagent reports), level-3 events, run rails from runs.ts and previews
// of uncommitted tool calls at the tail. Scrolling is reading.ts (§5.4).

import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { Context } from "../bridge/capabilities";
import { useRefreshOn, useResource } from "../agent/resource";
import { openPanel } from "../panel/state";
import { fullDate } from "../shell/time";
import { info } from "../shell/data";
import type { ConversationProps } from "../shell/slots";
import { pageVisible } from "../shell/state";
import { markShown } from "../state/attention";
import { prefs } from "../state/prefs";
import { profiles } from "../state/profile";
import { ReminderCard } from "../reminders";
import { at, cardKey, interleave, startOfDay } from "../reminders/feed";
import { idle, load, loadEarlier, loadGap, transcript, trim, type TranscriptStore } from "../state/transcript";
import { Avatar, Button, Icon, IconButton, Mark } from "../ui";
import type { ComponentChildren } from "preact";
import type { ChatQuote, Reminder } from "../bridge/types";
import { excerpt, replyRequest } from "../composer/reply";
import { GoalMark } from "../goal/mark";
import { reveal } from "../palette/palette";
import { bashDone, Body, firstLine, noticeText, Time, type Row, type RowContext } from "./body";
import type { RowItem } from "./completeness";
import { Rail, runOpen, RunEnd } from "./ledger";
import { CompactionMarker, CompactionStatus, DayDivider, GapRow, hhmm, LoadEarlier } from "./markers";
import { PendingMessages } from "./pending";
import { reading, readingKey } from "./reading";
import { parseBoardAction } from "../board/action";
import { layout, ledgerSizes, role, type Block, type FlowKind } from "./runs";
import "../ui/transcript.css";

export { Markdown } from "./body";

/** At most this many items stay mounted; older ones return through "Load earlier". */
export const maxMounted = 400;
const ownerClampLines = 30;

/** importedPrefix labels an imported user row: it is history, not the owner speaking here; the date because imported days often have no divider above. */
const importedPrefix = (iso?: string) => `Imported${iso ? " · " + fullDate(iso) : ""} · `;

/** Owner, steer, imported and legacy rows: a right-aligned bubble with a caption under its right edge. */
function Bubble({ row, ctx, kind, time }: { row: Row; ctx: RowContext; kind: "owner" | "steer" | "imported" | "legacy"; time: boolean }) {
  const [all, setAll] = useState(false);
  const long = (row.text?.text ?? "").split("\n").length > ownerClampLines;
  const slack = row.source?.via === "slack";
  const voice = row.source?.via === "voice";
  const prefix = kind === "imported" ? importedPrefix(row.created_at) : kind === "steer" ? "Steered · " : slack ? "via Slack · " : voice ? "Voice · " : "";
  const action = !voice && kind !== "imported" && parseBoardAction(row.text?.text);
  if (action) {
    return (
      <div class="owner">
        <div class="bubble board-action">
          <b>Board: {action.label}</b>
          <details>
            <summary>{action.origin}</summary>
            <pre>{action.payload}</pre>
          </details>
        </div>
        <span class={`cap${time || prefix ? "" : " quiet"}`}>
          <Time iso={row.created_at} prefix={prefix} />
        </span>
      </div>
    );
  }
  return (
    <div class="owner">
      {row.quote && kind !== "imported" && <ReplyQuote quote={row.quote} ctx={ctx} />}
      <div class={`bubble${long && !all ? " clamp" : ""}`}>
        <Body row={row} ctx={ctx} markdown={kind !== "legacy"} />
      </div>
      {long && (
        <button type="button" class="bubble-more" onClick={() => setAll(!all)}>
          {all ? "Show less" : "Show all"}
        </button>
      )}
      <span class={`cap${time || prefix || kind === "legacy" || row.source?.goal ? "" : " quiet"}`}>
        {voice && <Icon name="mic" size={12} />}
        {row.source?.goal && <GoalMark />}
        {kind === "legacy" ? "Earlier message" : <Time iso={row.created_at} prefix={prefix} />}
      </span>
    </div>
  );
}

/** ReplyAction asks the composer to quote this agent message; shown on hover or focus, always on touch screens. */
function ReplyAction({ row, ctx, float }: { row: Row; ctx: RowContext; float: boolean }) {
  const text = row.text?.text ?? "";
  const reply = () => (replyRequest.value = { profileId: ctx.profileId, conversationId: ctx.conversationId, reply: { key: `m:${row.id}`, text: excerpt(text), audience: "local" } });
  return <IconButton icon="reply" dense class={`reply-action${float ? " float" : ""}`} label="Reply" onClick={reply} />;
}

function AgentWords({ row, ctx, head }: { row: Row; ctx: RowContext; head: boolean }) {
  const replies = !!ctx.replies && !!row.text?.text.trim();
  return (
    <div class={`agent-msg${replies ? " replyable" : ""}${replies && !head ? " float-reply" : ""}`}>
      {head && (
        <div class="msg-head">
          <Mark size={16} />
          <b class="t1">{ctx.agentName}</b>
          <Time iso={row.created_at} />
          {replies && <ReplyAction row={row} ctx={ctx} float={false} />}
        </div>
      )}
      {replies && !head && <ReplyAction row={row} ctx={ctx} float />}
      <Body row={row} ctx={ctx} markdown />
    </div>
  );
}

/** ReplyQuote is the agent message an owner row replies to; a click shows the original, loading it when it is not. */
function ReplyQuote({ quote, ctx }: { quote: ChatQuote; ctx: RowContext }) {
  if (quote.missing) {
    return <p class="reply-missing">In reply to an earlier message</p>;
  }
  const id = Number(quote.key.slice(2));
  return (
    <button type="button" class="chat-quote" onClick={() => reveal(id, ctx.conversationId)}>
      <span class="chat-quote-who">{ctx.agentName}</span>
      <span class="chat-quote-text">{quote.text || "Attachment"}</span>
    </button>
  );
}

/** Report is a finished subagent's report card: never folded; the result (markdown) is clamped to 3 lines until Show more. */
function Report({ row, ctx }: { row: Row; ctx: RowContext }) {
  const [all, setAll] = useState(false);
  const [long, setLong] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const s = row.source ?? { kind: "subagent" };
  const status = s.status === "completed" ? "finished" : (s.status ?? "finished");
  useLayoutEffect(() => {
    const md = box.current?.querySelector(".md");
    if (!all && md) {
      setLong(md.scrollHeight > md.clientHeight + 1);
    }
  });
  return (
    <div class="notice">
      <Avatar name={s.name ?? "?"} />
      <div class="who">
        <b class="t1">{s.name}</b>
        <span class="t1">
          {status}
          {row.created_at ? ` · ${hhmm(row.created_at)}` : ""}
        </span>
      </div>
      <Button variant="ghost" size="sm" disabled={!s.id} onClick={() => s.id && openPanel({ kind: "subagent", conversationId: ctx.conversationId, childId: s.id })}>
        Open
        <Icon name="chevronRight" size={14} />
      </Button>
      <div ref={box} class={`excerpt-full${all ? "" : " clamp"}${long && !all ? " faded" : ""}`}>
        <Body row={row} ctx={ctx} markdown notice />
        {(long || all) && (
          <button type="button" class="excerpt-more" aria-expanded={all} onClick={() => setAll(!all)}>
            {all ? "Show less" : "Show more"}
          </button>
        )}
      </div>
    </div>
  );
}

/** eventLabel is the one-line caption of a level-3 event. */
function eventLabel(row: Row): string {
  const s = row.source ?? { kind: "" };
  const text = row.text?.text ?? "";
  switch (s.kind) {
    case "job":
      return `${s.job_kind === "heartbeat" ? "Heartbeat" : "Job"} "${s.name}" woke Stead`;
    case "agent":
      return `Message from ${s.relation}:${s.name}`;
    case "subagent":
      return `${s.name} ${s.update ? "update" : s.status}`;
    default:
      return [s.event, s.event === "bash-done" ? bashDone(text) : firstLine(noticeText(text))].filter(Boolean).join(" · ");
  }
}

/** Event is a level-3 caption line with a trailing hairline; a click shows its text. */
function Event({ row, ctx }: { row: Row; ctx: RowContext }) {
  const [open, setOpen] = useState(prefs.value.hostEvents === "expanded");
  return (
    <>
      <button type="button" class="event" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span class="t1">{eventLabel(row)}</span>
        {row.created_at && <span class="num">· {hhmm(row.created_at)}</span>}
      </button>
      {open && (
        <div class="event-body">
          <Body row={row} ctx={ctx} markdown={row.source?.kind === "agent" || row.source?.kind === "subagent"} notice />
        </div>
      )}
    </>
  );
}

function Flow({ item, kind, head, time, ctx }: { item: RowItem; kind: FlowKind; head: boolean; time: boolean; ctx: RowContext }) {
  const row = item.row as Row;
  return (
    <div class="item" data-key={item.key} data-id={row.id} data-answer={kind === "assistant" ? "" : undefined}>
      {kind === "assistant" ? (
        <AgentWords row={row} ctx={ctx} head={head} />
      ) : kind === "report" ? (
        <Report row={row} ctx={ctx} />
      ) : kind === "event" ? (
        <Event row={row} ctx={ctx} />
      ) : (
        <Bubble row={row} ctx={ctx} kind={kind} time={time} />
      )}
    </div>
  );
}

export interface TranscriptViewProps {
  store: TranscriptStore;
  agentName: string;
  /** summary_through of the context manifest; 0 when nothing is compacted. */
  summaryThrough: number;
  /** Fold boundaries kept while the owner reads (spec §5.2 rule 5; runs.ts LayoutInput.freeze). */
  freeze?: ReadonlyMap<string, number>;
  /** Agent prose offers Reply. */
  replies?: boolean;
  /** Due reminders and their card, placed among the rows by the time they were shown. */
  reminders?: readonly Reminder[];
  card?: (r: Reminder) => ComponentChildren;
  onFull?: () => void;
}

/** blockTime places a block against a reminder; a run's rows stay together under its first one. */
function blockTime(b: Block): number | undefined {
  switch (b.t) {
    case "day":
      return startOfDay(b.iso);
    case "flow":
      return at(b.item.row.created_at);
    case "rail":
      return at(b.entries.flatMap((e) => (e.t === "row" ? [e.item.row.created_at] : []))[0] ?? b.header?.run.started_at);
    default:
      return undefined;
  }
}

const blockKey = (b: Block): string =>
  b.t === "gap" ? b.item.key : b.t === "day" || b.t === "rail" || b.t === "end" ? b.key : b.t === "flow" ? b.item.key : "compaction";

/** livePreviews are the tool calls of the store with no committed step yet, oldest first. */
function livePreviews(store: TranscriptStore) {
  const committed = new Set(store.items.value.flatMap((i) => (i.kind === "row" && i.row.step ? [i.row.step.call_id] : [])));
  return [...store.previews.value.values()].filter((p) => !committed.has(p.call_id)).sort((a, b) => a.seq - b.seq);
}

/** TranscriptView renders a loaded transcript store. */
export function TranscriptView({ store, agentName, summaryThrough, freeze, replies = false, reminders, card = () => null, onFull }: TranscriptViewProps) {
  const items = store.items.value;
  const durations = store.durations.value;
  const previews = livePreviews(store);
  const ctx: RowContext = { profileId: store.profileId, conversationId: store.conversationId, agentName, replies, onFull };
  const blocks = layout({ items, runs: store.runs.value, previews, summaryThrough, open: runOpen.value, freeze });
  const block = (b: Block) => {
    switch (b.t) {
      case "gap":
        return <GapRow key={b.item.key} gap={b.item} onLoad={(g) => void loadGap(store, g)} />;
      case "day":
        return <DayDivider key={b.key} iso={b.iso} />;
      case "compaction":
        return <CompactionMarker key="compaction" through={b.through} />;
      case "flow":
        return <Flow key={blockKey(b)} item={b.item} kind={b.kind} head={b.head} time={b.time} ctx={ctx} />;
      case "rail":
        return <Rail key={b.key} block={b} ctx={ctx} durations={durations} allRuns={allRuns} />;
      case "end":
        return <RunEnd key={b.key} run={b.run} ctx={ctx} />;
    }
  };
  const allRuns = () => blocks.flatMap((b) => (b.t === "rail" && b.header ? [b.runId] : []));
  return (
    <div class="transcript" aria-live="off">
      {store.olderMore.value && store.error.value && <LoadEarlier onLoad={() => void loadEarlier(store)} />}
      {interleave(blocks.map((b) => ({ at: blockTime(b), node: block(b) })), reminders, card)}
      {store.error.value && <p class="error transcript-error">{store.error.value}</p>}
    </div>
  );
}

const words = new Set<string>(["owner", "steer", "assistant", "report"]);

/** Same modal rule as shell/keys.ts and notifications/route.ts: closing copies (leave.ts) are inert. */
const modalOpen = () => Array.from(document.querySelectorAll('[aria-modal="true"]')).some((m) => !m.closest("[inert]"));

/** Transcript is the shell's transcript slot: it loads the store of the selected conversation. */
export function Transcript({ store: profile, conversation }: ConversationProps) {
  const store = transcript(profile.profileId, conversation.id);
  const r = reading(readingKey(profile.profileId, conversation.id));
  const hasContext = conversation.origin !== "archive" && (info.value?.capabilities ?? []).includes("context");
  const [context, refresh] = useResource(`${profile.generation}/${profile.profileId}/${conversation.id}/${hasContext}`, () =>
    hasContext ? Context(profile.profileId, conversation.id) : Promise.resolve(null),
  );
  useRefreshOn(profile, conversation.id, ["run.finished"], ["context"], refresh);
  useEffect(() => {
    if (!store.loaded.value) {
      void load(store);
    }
  }, [store]);
  const newest = store.newest.value;
  const looking = pageVisible.value;
  const modalWatcher = useRef<MutationObserver | null>(null);
  const pendingSeen = useRef(0);
  const checkShown = (flush = true) => {
    // The Resident's replies are read in its Chat; these rows are its raw activity.
    if (conversation.resident || !pageVisible.peek() || !store.loaded.peek()) {
      return;
    }
    if (flush && modalOpen()) {
      if (!modalWatcher.current && typeof MutationObserver === "function") {
        modalWatcher.current = new MutationObserver(() => {
          if (!modalOpen()) {
            modalWatcher.current?.disconnect();
            modalWatcher.current = null;
            r.view.shown?.(true);
          }
        });
        modalWatcher.current.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-modal", "inert"] });
      }
      return;
    }
    const id = r.visibleAnswer();
    if (id > pendingSeen.current && (flush || !modalOpen())) {
      pendingSeen.current = id;
    }
    if (flush && pendingSeen.current > 0) {
      const send = pendingSeen.current;
      pendingSeen.current = 0;
      markShown(profile.profileId, conversation.id, { message_id: send });
    }
  };
  const items = store.items.value;
  const runRows = ledgerSizes(items, store.runs.value, livePreviews(store));
  r.view = {
    newest,
    runRows,
    loaded: store.loaded.value,
    oldest: items.find((i) => i.kind === "row")?.order ?? 0,
    olderMore: store.olderMore.value,
    // Automatic loading stops at the trim budget, or trimming and loading would refetch the same pages forever.
    loadEarlier: (intent) => store.olderMore.value && !store.error.value && (intent || store.items.value.length < maxMounted) && void loadEarlier(store),
    shown: checkShown,
  };
  useLayoutEffect(
    () => () => {
      r.flushShown();
      pendingSeen.current = 0;
    },
    [r],
  );
  useEffect(() => {
    if (looking) {
      checkShown();
    }
    return () => {
      modalWatcher.current?.disconnect();
      modalWatcher.current = null;
    };
  }, [looking, profile.profileId, conversation.id, conversation.resident, store, r]);
  const readingNow = r.mode.value === "reading";
  // While READING the fold boundary of a running run stays put; a run that ends folds at once (anchored).
  const freeze = readingNow ? r.runRows : undefined;
  useLayoutEffect(() => {
    if (r.mode.value !== "reading") {
      return;
    }
    const fresh = items.filter((i) => i.kind === "row" && i.row.id > r.baseline);
    const said = fresh.filter((i) => i.kind === "row" && words.has(role(i.row, false)));
    r.fresh.value = { words: said.length, work: fresh.length > said.length, first: said[0]?.key ?? "" };
  }, [items, readingNow]);
  useLayoutEffect(() => {
    const after = r.unseenAfter;
    if (after !== null && store.loaded.value) {
      const first = items.find((i) => i.kind === "row" && i.row.id > after && words.has(role(i.row, false)));
      r.anchorAt(first?.kind === "row" ? { key: first.key, id: first.row.id } : null, after);
    }
  }, [items, store.loaded.value]);
  useLayoutEffect(() => r.sync(), [items, store.previews.value, runOpen.value, readingNow, store.olderMore.value, conversation.reminders]);
  const count = items.length;
  useEffect(() => {
    if (count > maxMounted && r.mode.value === "following") {
      void idle(store).then(() => r.mode.value === "following" && trim(store, maxMounted));
    }
  }, [count]);
  // Arrival transitions (ui/transcript.css) start one frame after the first loaded paint, so opening a conversation animates nothing.
  const host = useRef<HTMLDivElement>(null);
  const loaded = store.loaded.value;
  useEffect(() => {
    if (!loaded) {
      return;
    }
    const f = requestAnimationFrame(() => host.current?.setAttribute("data-settled", ""));
    return () => cancelAnimationFrame(f);
  }, [loaded]);
  const agentName = profiles.value.find((p) => p.id === profile.profileId)?.name ?? "Stead";
  // Reply links an input to agent prose of a writable ordinary root; the Resident replies from its Chat.
  const replies = conversation.writable && !conversation.parent_id && !conversation.resident && conversation.origin !== "archive" && (info.value?.capabilities ?? []).includes("input.reply_to");
  return (
    <div class="transcript-host" ref={host}>
      <TranscriptView store={store} agentName={agentName} summaryThrough={context.data?.current_manifest.fold_count ? 0 : context.data?.current_manifest.summary_through ?? 0} freeze={freeze} replies={replies}
        reminders={conversation.reminders} card={(r) => <ReminderCard key={cardKey(r)} store={profile} conversation={conversation} reminder={r} />} onFull={() => checkShown(true)} />
      <PendingMessages profileId={profile.profileId} conversation={conversation} />
      <CompactionStatus store={profile} conversationId={conversation.id} state={context.data} />
    </div>
  );
}
