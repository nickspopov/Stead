// Resident settings fields: voice prompt, communication, Agreement guard,
// context sizes and Instructions with the exact preview the daemon renders.
// Name, model, mode and heartbeat belong to the sheet and heartbeat.tsx.

import { useEffect, useState } from "preact/hooks";
import type { ApiError, ResidentInstructions, ResidentSettings, ResidentSettingsView } from "../bridge/types";
import * as bridge from "../bridge/wails";
import "../ui/agent.css";
import "./fields.css";

export interface ResidentFieldsProps {
  profileId: string;
  view: ResidentSettingsView;
  settings: ResidentSettings;
  onChange: (next: ResidentSettings) => void;
  disabled: boolean;
}

/** Mirrors the store limit; the daemon enforces it. */
export const PROMPT_LIMIT = 64 * 1024;

const sizes: { key: "budgetTokens" | "tailTokens" | "segmentTokens" | "foldTokens" | "mergeFanIn"; label: string }[] = [
  { key: "budgetTokens", label: "Context budget" },
  { key: "tailTokens", label: "Verbatim tail" },
  { key: "segmentTokens", label: "Segment size" },
  { key: "foldTokens", label: "Fold size" },
  { key: "mergeFanIn", label: "Folds per merge" },
];

const notes: { key: keyof ResidentInstructions; label: string }[] = [
  { key: "communication", label: "Communication" },
  { key: "folding", label: "Folding" },
  { key: "recall", label: "Recall" },
  { key: "memory", label: "Memory" },
  { key: "heartbeat", label: "Heartbeat" },
  { key: "selfManagement", label: "Settings" },
];

/** canon is a key-order independent form of settings for comparison. */
function canon(value: unknown): string {
  const keys = new Set<string>();
  const walk = (v: unknown) => {
    if (v && typeof v === "object") {
      for (const [k, child] of Object.entries(v)) {
        keys.add(k);
        walk(child);
      }
    }
  };
  walk(value);
  return JSON.stringify(value, [...keys].sort());
}

const bytes = (text: string) => new TextEncoder().encode(text).length;

interface Preview {
  key: string;
  text: string;
  error: string;
}

/**
 * usePreview returns the Instructions block for settings. The view's block is
 * exact for the view's settings; any other draft is rendered by a daemon
 * preview, and until that answer arrives no text is shown as current.
 */
function usePreview(profileId: string, view: ResidentSettingsView, settings: ResidentSettings): Preview | null {
  const key = canon(settings);
  const own = key === canon(view.settings);
  const [preview, setPreview] = useState<Preview | null>(null);
  useEffect(() => {
    if (own) {
      return;
    }
    let live = true;
    const timer = setTimeout(() => {
      bridge.ResidentSave(profileId, { revision: view.revision, settings, preview: true }).then(
        (v) => live && setPreview({ key, text: v.instructions, error: "" }),
        (err: ApiError) => live && !bridge.isStale(err) && setPreview({ key, text: "", error: err?.message ?? String(err) }),
      );
    }, 250);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [profileId, view.revision, key, own]);
  if (own) {
    return { key, text: view.instructions, error: "" };
  }
  return preview?.key === key ? preview : null;
}

function Check(props: { id: string; label: string; checked: boolean; disabled: boolean; onChange: (v: boolean) => void; help?: string }) {
  return (
    <div class="rf-check">
      <label class="check-row" for={props.id}>
        <input id={props.id} type="checkbox" checked={props.checked} disabled={props.disabled} onChange={(e) => props.onChange((e.target as HTMLInputElement).checked)} />
        <span>{props.label}</span>
      </label>
      {props.help && <p class="as-note">{props.help}</p>}
    </div>
  );
}

export function ResidentFields({ profileId, view, settings, onChange, disabled }: ResidentFieldsProps) {
  const set = (patch: Partial<ResidentSettings>) => onChange({ ...settings, ...patch });
  const preview = usePreview(profileId, view, settings);
  const promptBytes = bytes(settings.prompt);
  const slack = view.slackEnabled || settings.slack.dm || settings.slack.mentions;
  const units = view.units ?? {};

  return (
    <div class="rf">
      <section class="as-sec" aria-label="Voice">
        <header class="as-sec-h">
          <h3 class="t1">Voice</h3>
        </header>
        <label class="as-label" for="rf-prompt">
          Resident prompt
        </label>
        <p class="as-note">
          Describe the character you want to talk with and the few principles that matter to you. Stead adds how its tools and environment work, so there is no need to explain them here.
          How you two talk is yours to work out together.
        </p>
        <textarea
          id="rf-prompt"
          class="field rf-prompt"
          rows={6}
          value={settings.prompt}
          disabled={disabled}
          spellcheck
          onInput={(e) => set({ prompt: (e.target as HTMLTextAreaElement).value })}
        />
        <p class={promptBytes > PROMPT_LIMIT ? "as-note err" : "as-note"}>
          {promptBytes.toLocaleString("en-US")} of {PROMPT_LIMIT.toLocaleString("en-US")} bytes
        </p>
      </section>

      <section class="as-sec" aria-label="Communication">
        <header class="as-sec-h">
          <h3 class="t1">Communication</h3>
        </header>
        <Check id="rf-auto" label="Reply automatically" checked={settings.autoReply} disabled={disabled} onChange={(autoReply) => set({ autoReply })} help="When off, only explicit replies and reactions reach you. Other text stays in Activity." />
        {slack && (
          <>
            <Check id="rf-dm" label="Route Slack direct messages here" checked={settings.slack.dm} disabled={disabled} onChange={(dm) => set({ slack: { ...settings.slack, dm } })} />
            <Check
              id="rf-mentions"
              label="Route Slack @mentions here"
              checked={settings.slack.mentions}
              disabled={disabled}
              onChange={(mentions) => set({ slack: { ...settings.slack, mentions } })}
              help="Routing your messages here does not grant permission to post elsewhere."
            />
          </>
        )}
      </section>

      <section class="as-sec" aria-label="Agreement">
        <header class="as-sec-h">
          <h3 class="t1">Agreement</h3>
        </header>
        <p class="as-note">
          You and the Resident may agree on how you work together and keep it in AGREEMENT.md at the root of memory. It is shared across this profile. You choose the format; Stead does not enforce its terms.
        </p>
        <Check
          id="rf-agreement"
          label="Guard AGREEMENT.md"
          checked={settings.agreement}
          disabled={disabled}
          onChange={(agreement) => set({ agreement })}
          help="While guarded, only this Resident, and only while it is On, can write or delete AGREEMENT.md through Stead; other conversations, subagents and reflection are refused. Direct Git edits are not blocked. An existing file is never guarded until you turn this on."
        />
      </section>

      <details class="as-sec">
        <summary>Context and cache</summary>
        <div class="rf-sizes">
          {sizes.map(({ key, label }) => (
            <div class="rf-size" key={key}>
              <label class="as-label" for={`rf-${key}`}>
                {label}
              </label>
              <input
                id={`rf-${key}`}
                class="field-input"
                type="number"
                min={1}
                step={1}
                value={settings[key]}
                disabled={disabled}
                onInput={(e) => set({ [key]: parseInt((e.target as HTMLInputElement).value, 10) || 0 })}
              />
              {units[key] && <p class="as-note">{units[key]}</p>}
            </div>
          ))}
        </div>
        <div class="form-row rf-prewarm">
          <span class="as-label">Cache prewarm</span>
          <span>{view.prewarm === "unsupported" ? "Unavailable" : view.prewarm}</span>
        </div>
        {view.prewarm === "unsupported" && <p class="as-note">This version of Stead does not keep the provider cache warm between runs; nothing is sent to keep it warm.</p>}
      </details>

      <details class="as-sec">
        <summary>Instructions and preview</summary>
        <p class="as-note">Notes Stead writes about how the environment works, built from the current settings. Turning a note off changes no capability or sending rule.</p>
        <div class="rf-notes">
          {notes.map(({ key, label }) => (
            <Check
              key={key}
              id={`rf-i-${key}`}
              label={label}
              checked={settings.instructions[key]}
              disabled={disabled}
              onChange={(v) => set({ instructions: { ...settings.instructions, [key]: v } })}
            />
          ))}
        </div>
        <p class="as-label">Preview of the next run</p>
        {preview === null ? (
          <p class="as-note" role="status">
            Updating the preview…
          </p>
        ) : preview.error ? (
          <p class="as-note err" role="alert">
            {preview.error}
          </p>
        ) : preview.text ? (
          <pre class="rf-preview" aria-label="Instructions preview">
            {preview.text}
          </pre>
        ) : (
          <p class="as-note">The next run shows no Instructions block.</p>
        )}
      </details>
      {view.applies && <p class="as-note rf-applies">{view.applies}</p>}
    </div>
  );
}
