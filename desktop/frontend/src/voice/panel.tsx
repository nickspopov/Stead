// Voice (desktop window only): the Voice and History buttons beside Send, and the
// floating panel. The panel is global: it stays on screen across conversation
// switches and always shows the conversation the session started in. The session
// itself lives in ./controller.

import { signal } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import type { Conversation } from "../bridge/types";
import { conversationTitle, selectConversation } from "../shell/data";
import type { ConversationProps } from "../shell/slots";
import { Button, IconButton, Icon, Popover, Tooltip } from "../ui";
import { endVoice, startVoice, toggleMute, voice, type VoiceState } from "./controller";
import { VoiceHistory } from "./history";
import "./voice.css";

const DISCLOSURE = "Your voice and this conversation's recent messages are sent to OpenAI. The transcript is saved to this conversation.";
const phaseLabel: Record<VoiceState["phase"], string> = { connecting: "Connecting…", listening: "Listening", speaking: "Speaking", error: "Error" };

/** minimized collapses the panel to a chip; a new session opens expanded. */
export const minimized = signal(false);

export function voiceAvailable(profileId: string, c: Conversation): boolean {
  return profileId === "default" && c.writable && c.origin === "local" && !c.parent_id;
}

export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const mm = String(Math.floor(s / 60) % 60);
  const ss = String(s % 60).padStart(2, "0");
  return s >= 3600 ? `${Math.floor(s / 3600)}:${mm.padStart(2, "0")}:${ss}` : `${mm}:${ss}`;
}

function Elapsed({ started }: { started: number }) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  return (
    <span class="voice-time" role="timer">
      {clock(now - started)}
    </span>
  );
}

function Orb({ v, small }: { v: VoiceState; small?: boolean }) {
  return <span class={small ? "voice-orb sm" : "voice-orb"} data-phase={v.phase} data-muted={v.muted || undefined} style={{ "--level": String(v.muted ? 0 : v.level) }} aria-hidden="true" />;
}

export function VoiceControls({ store, conversation }: ConversationProps) {
  const [history, setHistory] = useState(false);
  const anchor = useRef<HTMLSpanElement>(null);
  if (!voiceAvailable(store.profileId, conversation)) {
    return null;
  }
  const v = voice.value;
  const here = v?.phase !== "error" && v?.conversationID === conversation.id;
  const busy = v && v.phase !== "error" && !here ? `Voice is on in ${v.title}` : "";
  const start = () => {
    if (here) {
      minimized.value = false;
      return;
    }
    minimized.value = false;
    startVoice(store.profileId, conversation.id, conversationTitle(conversation));
  };
  return (
    <span class="voice-controls">
      <span ref={anchor}>
        <IconButton icon="clock" label="Voice transcripts" dense on={history} aria-expanded={history} onClick={() => setHistory(!history)} />
      </span>
      {history && (
        <Popover label="Voice transcripts" class="voice-history-pop" anchor={anchor.current} side="top" align="end" onClose={() => setHistory(false)}>
          <VoiceHistory profile={store.profileId} conversationID={conversation.id} />
        </Popover>
      )}
      <Button variant="ghost" size="sm" class={here ? "voice-btn on" : "voice-btn"} aria-pressed={here} disabled={!!busy} tip={busy || (here ? "Show voice" : `Talk with Stead · ${DISCLOSURE}`)} onClick={start}>
        {here && v ? <Orb v={v} small /> : <Icon name="mic" size={14} />}
        Voice
      </Button>
    </span>
  );
}

export function VoicePanel() {
  const v = voice.value;
  if (!v) {
    return null;
  }
  const status = v.phase === "listening" && v.muted ? "Muted" : phaseLabel[v.phase];
  if (minimized.value && v.phase !== "error") {
    return (
      <div class="voice-chip" role="region" aria-label="Voice">
        <button type="button" class="voice-chip-open" aria-label={`Show voice · ${v.title} · ${status}`} onClick={() => (minimized.value = false)}>
          <Orb v={v} small />
          <span class="voice-chip-title">{v.title}</span>
          <Elapsed started={v.started} />
        </button>
        <IconButton icon={v.muted ? "micOff" : "mic"} label={v.muted ? "Unmute" : "Mute"} dense on={v.muted} onClick={toggleMute} />
        <IconButton icon="x" label="End voice" dense onClick={endVoice} />
      </div>
    );
  }
  return (
    <section
      class="voice-panel"
      aria-label="Voice"
      data-phase={v.phase}
      onKeyDown={(e) => {
        if (e.key === "Escape") {
          e.preventDefault();
          minimized.value = true;
        }
      }}
    >
      <header class="voice-head">
        <span class="voice-phase" aria-live="polite">
          {status}
        </span>
        {v.phase !== "error" && <Elapsed started={v.started} />}
        <span class="spacer" />
        {v.phase !== "error" && <IconButton icon="chevronDown" label="Minimize" dense onClick={() => (minimized.value = true)} />}
      </header>
      <Tooltip text="Open conversation">
        <button type="button" class="voice-title" onClick={() => selectConversation(v.conversationID)}>
          {v.title}
        </button>
      </Tooltip>
      <div class="voice-stage">
        <Orb v={v} />
      </div>
      {v.error && (
        <p class="voice-error" role="alert">
          <Icon name="alert" size={14} />
          <span>{v.error}</span>
        </p>
      )}
      {v.tasks.length > 0 && (
        <ul class="voice-tasks" aria-label="Voice tasks">
          {v.tasks.map((t) => (
            <li key={t.id} data-status={t.status}>
              <span class="voice-task-text">{t.text}</span>
              <span class="voice-task-status">{t.status}</span>
            </li>
          ))}
        </ul>
      )}
      <p class="voice-note">{DISCLOSURE}</p>
      <footer class="voice-acts">
        {v.phase !== "error" && <Button aria-pressed={v.muted} onClick={toggleMute}>
          <Icon name={v.muted ? "micOff" : "mic"} size={14} />
          {v.muted ? "Unmute" : "Mute"}
        </Button>}
        <Button variant="danger" onClick={endVoice}>
          End
        </Button>
      </footer>
    </section>
  );
}
