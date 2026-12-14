// Voice settings: the per-agent voice with a short paid preview (Agent sheet,
// desktop and web) and the host's OpenAI key, shared by every agent (Settings,
// desktop window only). The key is write-only: the page never reads it back.

import { useEffect, useState } from "preact/hooks";
import { scoped } from "../bridge/wails";
import type { SectionProps } from "../shell/slots";
import { slots } from "../shell/slots";
import { announce } from "../shell/state";
import { activeStore } from "../state/profile";
import { Badge, Button, Icon } from "../ui";
import { voice } from "./controller";
import { preview, startPreview, stopPreview } from "./preview";
import "./settings.css";

export interface VoiceSettings {
  configured: boolean;
  voice: string;
  voices: string[];
}

export const PREVIEW_DISCLOSURE =
  "Preview plays a short greeting in this voice. It is a paid OpenAI session billed to this host's key. The microphone is not used.";

export function VoiceSection({ store }: SectionProps) {
  const profile = store.profileId;
  const [settings, setSettings] = useState<VoiceSettings | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let live = true;
    setSettings(null);
    setError("");
    scoped<VoiceSettings>("VoiceSettings", profile).then(
      (s) => live && setSettings(s),
      () => live && setError("Voice settings are unavailable."),
    );
    return () => {
      live = false;
      stopPreview();
    };
  }, [profile, store.generation]);

  const choose = async (name: string) => {
    stopPreview();
    setBusy(true);
    setError("");
    try {
      setSettings(await scoped<VoiceSettings>("SetVoice", profile, name));
      announce(`Voice set to ${name}`);
    } catch {
      setError("Could not change the voice.");
    } finally {
      setBusy(false);
    }
  };

  const call = voice.value && voice.value.phase !== "error";
  const mine = preview.value?.profile === profile ? preview.value : null;
  const playing = !!mine && mine.phase !== "error";
  const reason = window.isSecureContext === false ? "Voice requires HTTPS or localhost" : !settings?.configured ? "Voice needs an OpenAI key" : call ? "End the voice call first" : undefined;
  return (
    <section class="as-sec" aria-label="Voice">
      <header class="as-sec-h">
        <h3 class="t1">Voice</h3>
      </header>
      {settings && (
        <>
          <div class="voice-set">
            <label class="as-label" for="voice-choice">
              Voice
            </label>
            <select id="voice-choice" class="field-input" value={settings.voice} disabled={busy} onChange={(e) => void choose((e.target as HTMLSelectElement).value)}>
              {settings.voices.map((v) => (
                <option key={v} value={v}>
                  {v}
                </option>
              ))}
            </select>
            <Button size="sm" class="voice-preview" aria-pressed={playing} disabled={!!reason || busy} tip={reason} onClick={() => (playing ? stopPreview() : startPreview(profile, settings.voice))}>
              <Icon name={playing ? "stop" : "play"} size={14} />
              {playing ? "Stop" : "Preview"}
            </Button>
          </div>
          <p class="as-note">{window.isSecureContext === false ? "Voice requires HTTPS or localhost." : PREVIEW_DISCLOSURE}</p>
          {mine?.phase === "connecting" && <p class="as-note" role="status">Connecting…</p>}
          {mine?.phase === "error" && <p class="as-note err" role="alert">The preview could not play. Try again later.</p>}
          {!settings.configured && (
            <p class="as-note">{slots.connection ? "Voice is off until the owner runs stead voice set-key on the host." : "Voice is off until you add an OpenAI key in Settings."}</p>
          )}
        </>
      )}
      {error && <p class="as-note err">{error}</p>}
    </section>
  );
}

/** VoiceKey adds, replaces or removes the host's OpenAI key (desktop Settings only). */
export function VoiceKey() {
  const profile = activeStore.value.profileId;
  const generation = activeStore.value.generation;
  const [configured, setConfigured] = useState<boolean | null>(null);
  const [mode, setMode] = useState<"idle" | "edit" | "remove">("idle");
  const [key, setKey] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let live = true;
    setConfigured(null);
    scoped<VoiceSettings>("VoiceSettings", profile).then(
      (s) => live && setConfigured(s.configured),
      () => live && setError("The key status is unavailable."),
    );
    return () => {
      live = false;
    };
  }, [profile, generation]);

  const reset = () => {
    setKey("");
    setMode("idle");
    setError("");
  };
  const mutate = async (run: () => Promise<boolean>, done: string, failed: string) => {
    setBusy(true);
    setError("");
    try {
      setConfigured(await run());
      setMode("idle");
      announce(done);
    } catch {
      setError(failed);
    } finally {
      setBusy(false);
    }
  };
  const save = (e: Event) => {
    e.preventDefault();
    const value = key.trim();
    setKey("");
    if (value) void mutate(() => scoped<boolean>("SetVoiceKey", profile, value), "OpenAI key saved", "Could not save the key.");
  };
  const remove = () => void mutate(() => scoped<boolean>("RemoveVoiceKey", profile), "OpenAI key removed", "Could not remove the key.");

  return (
    <div class="voice-key">
      <div class="form-row">
        <span class="form-label">OpenAI key</span>
        {configured !== null && <Badge tone={configured ? "ok" : "neutral"}>{configured ? "set" : "not set"}</Badge>}
      </div>
      <p class="muted voice-key-note">Used by voice calls and previews of every agent on this host. It is stored on this computer and never shown again.</p>
      {mode === "edit" && (
        <form class="voice-key-form" onSubmit={save}>
          <input type="password" class="field-input" aria-label="OpenAI API key" placeholder="sk-…" value={key} autocomplete="off" spellcheck={false} onInput={(e) => setKey((e.target as HTMLInputElement).value)} />
          <span class="voice-key-acts">
            <Button onClick={reset}>Cancel</Button>
            <Button variant="primary" type="submit" disabled={busy || !key.trim()}>
              Save key
            </Button>
          </span>
        </form>
      )}
      {mode === "remove" && (
        <div class="voice-key-form" role="group" aria-label="Confirm removal">
          <p class="voice-key-note">Remove the OpenAI key? Voice stops working for every agent until a key is added again.</p>
          <span class="voice-key-acts">
            <Button onClick={reset}>Cancel</Button>
            <Button variant="danger" disabled={busy} onClick={remove}>
              Remove key
            </Button>
          </span>
        </div>
      )}
      {mode === "idle" && configured !== null && (
        <span class="voice-key-acts">
          <Button onClick={() => setMode("edit")}>{configured ? "Replace key…" : "Add key…"}</Button>
          {configured && (
            <Button variant="danger" onClick={() => setMode("remove")}>
              Remove…
            </Button>
          )}
        </span>
      )}
      {error && <p class="error">{error}</p>}
    </div>
  );
}
