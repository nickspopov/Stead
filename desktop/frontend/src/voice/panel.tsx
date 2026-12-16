// Voice: the Voice and Calls buttons beside Send, and the floating panel. The panel is global: it stays on screen across conversation
// switches and always shows the conversation the session started in. The session
// itself lives in ./controller.

import { signal } from "@preact/signals";
import { useEffect, useState } from "preact/hooks";
import type { Conversation } from "../bridge/types";
import { conversationTitle, selectConversation } from "../shell/data";
import type { ConversationProps } from "../shell/slots";
import { closePanel, openPanel, panelStack } from "../panel/state";
import { Button, IconButton, Icon, Tooltip } from "../ui";
import { endVoice, startVoice, toggleMute, voice, type VoiceState } from "./controller";
import { clock } from "./history";
import "./voice.css";

const DISCLOSURE = "Your voice and this conversation's recent messages are sent to OpenAI. The transcript is saved to this conversation.";
const phaseLabel: Record<VoiceState["phase"], string> = { connecting: "Connecting…", listening: "Listening", speaking: "Speaking", error: "Error" };

/** minimized collapses the panel to a chip; a new session opens expanded. */
export const minimized = signal(false);

export function voiceAvailable(profileId: string, c: Conversation): boolean {
  return !!profileId && c.writable && c.origin === "local" && !c.parent_id && (!c.resident || c.resident.mode === "on");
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
  if (!voiceAvailable(store.profileId, conversation)) {
    return null;
  }
  const v = voice.value;
  const here = v?.phase !== "error" && v?.conversationID === conversation.id;
  const top = panelStack.value.at(-1);
  const calls = top?.kind === "voice" && top.conversationId === conversation.id;
  const busy = v && v.phase !== "error" && !here ? `Voice is on in ${v.title}` : "";
  const start = () => {
    if (here) {
      minimized.value = false;
      return;
    }
    minimized.value = false;
    startVoice(store.profileId, conversation.id, conversationTitle(conversation), conversation.resident?.epoch ?? 0);
  };
  return (
    <span class="voice-controls">
      <IconButton icon="clock" label="Voice calls" dense on={calls} onClick={() => (calls ? closePanel() : openPanel({ kind: "voice", conversationId: conversation.id }))} />
      <Button variant="ghost" size="sm" class={here ? "voice-btn on" : "voice-btn"} aria-label="Voice" aria-pressed={here} disabled={!!busy} tip={busy || (here ? "Show voice" : `Talk with Stead · ${DISCLOSURE}`)} onClick={start}>
        {here && v ? <Orb v={v} small /> : <Icon name="mic" size={14} />}
        <span class="voice-btn-label">Voice</span>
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
