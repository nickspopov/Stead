// Voice call archive in the side panel: calls of a conversation grouped by day,
// and one call as timestamped turns with its requests linked to the chat.
import { signal, type Signal } from "@preact/signals";
import { useEffect } from "preact/hooks";
import { generation } from "../bridge/events";
import { scoped } from "../bridge/wails";
import { Frame, Loading, viewProps } from "../panel/frame";
import { closePanel, openPanel } from "../panel/state";
import { reveal } from "../palette/palette";
import { selectConversation, shownConversation } from "../shell/data";
import { announce, phone } from "../shell/state";
import { hhmm } from "../shell/time";
import { profiles, type ProfileStore } from "../state/profile";
import { transcript } from "../state/transcript";
import { Avatar, Button, Icon, Mark } from "../ui";
import "./history.css";

export interface VoiceFrame {
  speaker: "owner" | "assistant" | "delegation";
  /** Milliseconds since the call started. */
  start_ms: number;
  end_ms: number;
  text?: string;
  request_id?: string;
}

export interface VoiceCall {
  id: string;
  started_at: string;
  /** Calls saved before frames existed: one plain text, shown as is. */
  text?: string;
  frames?: VoiceFrame[];
}

interface Page {
  calls: VoiceCall[];
  next: number;
}

export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const mm = String(Math.floor(s / 60) % 60);
  const ss = String(s % 60).padStart(2, "0");
  return s >= 3600 ? `${Math.floor(s / 3600)}:${mm.padStart(2, "0")}:${ss}` : `${mm}:${ss}`;
}

interface Archive {
  calls: VoiceCall[];
  next: number;
  loaded: boolean;
  loading: boolean;
  error: string;
}

/** One archive is cached: the last conversation whose calls were shown. */
let cached: { key: string; archive: Signal<Archive> } | undefined;
const keyOf = (profile: string, conversationID: string) => `${generation.peek()}\n${profile}\n${conversationID}`;

function archiveOf(profile: string, conversationID: string): Signal<Archive> {
  generation.value;
  const key = keyOf(profile, conversationID);
  if (cached?.key !== key) cached = { key, archive: signal({ calls: [], next: 0, loaded: false, loading: false, error: "" }) };
  return cached.archive;
}

/**
 * savedFrames shows frames the controller saved in the cached archive, without a read.
 * count is the call's saved frame total including these; frames a read already brought are skipped.
 */
export function savedFrames(profile: string, conversationID: string, callID: string, started: number, frames: VoiceFrame[], count: number): void {
  if (cached?.key !== keyOf(profile, conversationID)) return;
  const a = cached.archive;
  const cur = a.peek();
  const call = cur.calls.find((c) => c.id === callID);
  const have = call?.frames ?? [];
  if (have.length >= count) return;
  const fresh = frames.slice(Math.max(0, have.length - (count - frames.length)));
  const calls = call
    ? cur.calls.map((c) => (c === call ? { ...c, frames: [...have, ...fresh] } : c))
    : [{ id: callID, started_at: new Date(started).toISOString(), frames: fresh }, ...cur.calls];
  a.value = { ...cur, calls };
}

/** read merges one page into the archive; cursor 0 rereads the newest page and keeps how far back it was read. */
async function read(a: Signal<Archive>, profile: string, conversationID: string, cursor: number) {
  a.value = { ...a.peek(), loading: true, error: "" };
  try {
    const page = await scoped<Page>("VoiceHistory", profile, conversationID, cursor);
    const cur = a.peek();
    const byID = new Map(cur.calls.map((c) => [c.id, c]));
    // A read that started before an append must not replace the frames savedFrames added since.
    page.calls.forEach((c) => {
      const known = byID.get(c.id);
      if (!known || (known.frames?.length ?? 0) <= (c.frames?.length ?? 0)) byID.set(c.id, c);
    });
    const calls = [...byID.values()].sort((x, y) => Date.parse(y.started_at) - Date.parse(x.started_at));
    a.value = { calls, next: cursor === 0 && cur.loaded ? cur.next : page.next, loaded: true, loading: false, error: "" };
  } catch {
    a.value = { ...a.peek(), loading: false, error: "Could not load voice calls." };
  }
}

/** useArchive rereads the newest page when a view opens; saved frames arrive through savedFrames. */
function useArchive(store: ProfileStore, conversationID: string): [Signal<Archive>, Archive] {
  const a = archiveOf(store.profileId, conversationID);
  useEffect(() => void read(a, store.profileId, conversationID, 0), [a]);
  return [a, a.value];
}

export type Entry =
  | { kind: "turn"; speaker: "owner" | "assistant"; start: number; end: number; text: string }
  | { kind: "request"; start: number; requestID: string };

/** A short reply from the other side while one side keeps talking does not end that side's turn. */
const backchannelMs = 2000;

/**
 * entries orders a call's frames by start into turns: fragments of one speaker join
 * unless the other side spoke after the speaker's turn ended; a short backchannel
 * does not count while the speaker's pause stays short. Request markers never split a turn.
 */
export function entries(frames: VoiceFrame[]): Entry[] {
  const out: Entry[] = [];
  const last = new Map<string, Extract<Entry, { kind: "turn" }>>();
  for (const f of [...frames].sort((a, b) => a.start_ms - b.start_ms)) {
    if (f.speaker === "delegation") {
      if (f.request_id) out.push({ kind: "request", start: f.start_ms, requestID: f.request_id });
      continue;
    }
    const turn = last.get(f.speaker);
    const other = last.get(f.speaker === "owner" ? "assistant" : "owner");
    const crossed = turn && other && other.start < f.start_ms && other.end > turn.end;
    if (turn && f.start_ms - turn.end <= backchannelMs && (!crossed || other.end - other.start <= backchannelMs)) {
      turn.text += f.text ?? "";
      turn.end = Math.max(turn.end, f.end_ms);
    } else {
      const next = { kind: "turn" as const, speaker: f.speaker, start: f.start_ms, end: f.end_ms, text: f.text ?? "" };
      last.set(f.speaker, next);
      out.push(next);
    }
  }
  return out.flatMap<Entry>((e) => (e.kind === "request" ? [e] : e.text.trim() ? [{ ...e, text: e.text.trim() }] : []));
}

const callEnd = (c: VoiceCall) => (c.frames ?? []).reduce((m, f) => Math.max(m, f.end_ms), 0);

function excerpt(c: VoiceCall): string {
  if (!c.frames) return (c.text ?? "").trim().split("\n")[0];
  const turns = entries(c.frames).filter((e) => e.kind === "turn");
  return (turns.find((e) => e.speaker === "owner") ?? turns[0])?.text ?? "";
}

function dayLabel(ms: number, now = Date.now()): string {
  const day = new Date(ms).toDateString();
  if (day === new Date(now).toDateString()) return "Today";
  const yesterday = new Date(now);
  yesterday.setDate(yesterday.getDate() - 1);
  if (day === yesterday.toDateString()) return "Yesterday";
  const d = new Date(ms);
  return d.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric", ...(d.getFullYear() === new Date(now).getFullYear() ? {} : { year: "numeric" }) });
}

const agentName = (store: ProfileStore) => profiles.value.find((p) => p.id === store.profileId)?.name ?? "Stead";

export function VoiceCallsView({ conversationId }: { conversationId: string }) {
  const { store } = viewProps(conversationId);
  const [a, state] = useArchive(store, conversationId);
  const days: { label: string; calls: VoiceCall[] }[] = [];
  for (const c of state.calls) {
    const label = dayLabel(Date.parse(c.started_at));
    if (days.at(-1)?.label === label) days.at(-1)!.calls.push(c);
    else days.push({ label, calls: [c] });
  }
  return (
    <Frame lead={<Icon name="mic" size={16} />} heading="Voice calls">
      {!state.loaded ? (
        <Loading error={state.error} what="voice calls" />
      ) : !state.calls.length ? (
        <p class="pnote">No voice calls yet. Transcripts of calls in this conversation appear here.</p>
      ) : (
        days.map((d) => (
          <section class="sec vcalls" key={d.label} aria-label={d.label}>
            <div class="sec-h">
              <b>{d.label}</b>
            </div>
            {d.calls.map((c) => {
              const end = callEnd(c);
              return (
                <button key={c.id} type="button" class="vcall" onClick={() => openPanel({ kind: "voice", conversationId, callId: c.id }, true)}>
                  <span class="vcall-meta">
                    <span class="num">{hhmm(Date.parse(c.started_at))}</span>
                    {end > 0 && <span class="num">{clock(end)}</span>}
                  </span>
                  <span class="vcall-text">{excerpt(c) || "No speech"}</span>
                  <Icon name="chevronRight" size={14} />
                </button>
              );
            })}
          </section>
        ))
      )}
      {state.loaded && state.error && <p class="pnote err">{state.error}</p>}
      {state.loaded && state.next > 0 && (
        <Button size="sm" variant="ghost" disabled={state.loading} onClick={() => void read(a, store.profileId, conversationId, state.next)}>
          Older calls
        </Button>
      )}
    </Frame>
  );
}

/** requestRow finds the chat message a voice request became, among the rows the transcript has loaded. */
function requestRow(store: ProfileStore, conversationID: string, requestID: string) {
  for (const item of transcript(store.profileId, conversationID).items.value) {
    if (item.kind === "row" && item.row.source?.request_id === requestID) return item.row;
  }
  return undefined;
}

function plain(call: VoiceCall, list: Entry[], name: string): string {
  if (!call.frames) return (call.text ?? "").trim();
  return list.map((e) => `[${clock(e.start)}] ${e.kind === "request" ? "Request sent to chat" : `${e.speaker === "owner" ? "You" : name}: ${e.text}`}`).join("\n");
}

function Request({ at, row, show }: { at: number; row: number | undefined; show: (id: number) => void }) {
  return (
    <li class="vreq">
      <Icon name="message" size={14} />
      <span class="vreq-text">Request sent to chat</span>
      <span class="time num">{clock(at)}</span>
      {row !== undefined && (
        <Button size="sm" variant="ghost" onClick={() => show(row)}>
          Show in chat
        </Button>
      )}
    </li>
  );
}

export function VoiceCallView({ conversationId, callId }: { conversationId: string; callId: string }) {
  const { store } = viewProps(conversationId);
  const [a, state] = useArchive(store, conversationId);
  const call = state.calls.find((c) => c.id === callId);
  const more = state.loaded && !call && state.next > 0 && !state.loading && !state.error;
  useEffect(() => {
    if (more) void read(a, store.profileId, conversationId, state.next);
  }, [more]);
  if (!call) {
    return (
      <Frame heading="Voice call">
        {state.loaded && !state.next && !state.loading ? <p class="pnote">This call is no longer listed.</p> : <Loading error={state.error} what="call" />}
      </Frame>
    );
  }
  const name = agentName(store);
  const started = Date.parse(call.started_at);
  const list = call.frames ? entries(call.frames) : [];
  const show = (id: number) => {
    if (phone.value) closePanel();
    if (shownConversation(store)?.id !== conversationId) selectConversation(conversationId);
    reveal(id);
  };
  const copy = () => void navigator.clipboard?.writeText(plain(call, list, name)).then(() => announce("Transcript copied"));
  const end = callEnd(call);
  return (
    <Frame
      lead={<Icon name="mic" size={16} />}
      heading={`Voice call · ${dayLabel(started)} ${hhmm(started)}`}
      foot={
        <Button size="sm" onClick={copy}>
          <Icon name="copy" size={14} />
          Copy transcript
        </Button>
      }
    >
      {end > 0 && (
        <div class="pstate">
          <span class="t1 num">{clock(end)}</span>
        </div>
      )}
      {!call.frames ? (
        <div class="vlegacy">{call.text}</div>
      ) : !list.length ? (
        <p class="pnote">No speech was saved for this call.</p>
      ) : (
        <ol class="vturns" aria-label="Transcript">
          {list.map((e, i) =>
            e.kind === "turn" ? (
              <li key={i} class="vturn" data-speaker={e.speaker}>
                <div class="msg-head">
                  {e.speaker === "owner" ? <Avatar name="You" size={20} /> : <Mark size={16} />}
                  <b class="t1">{e.speaker === "owner" ? "You" : name}</b>
                  <span class="time num">{clock(e.start)}</span>
                </div>
                <p class="vturn-text">{e.text}</p>
              </li>
            ) : (
              <Request key={i} at={e.start} row={requestRow(store, conversationId, e.requestID)?.id} show={show} />
            ),
          )}
        </ol>
      )}
      {state.error && <p class="pnote err">Refresh failed: {state.error}</p>}
    </Frame>
  );
}
