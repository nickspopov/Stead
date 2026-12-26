// Resident settings fields: voice prompt, communication, Agreement guard,
// context sizes, Instructions and voice calls with the exact previews the daemon renders.
// Name, model, mode and heartbeat belong to the sheet and heartbeat.tsx.

import type { ComponentChildren } from "preact";
import { useEffect, useState } from "preact/hooks";
import type { ApiError, ResidentInstructions, ResidentSettings, ResidentSettingsView, ResidentVoicePreview } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { Button } from "../ui";
import "../ui/agent.css";
import "./fields.css";

export interface ResidentFieldsProps {
  profileId: string;
  view: ResidentSettingsView;
  settings: ResidentSettings;
  onChange: (next: ResidentSettings) => void;
  disabled: boolean;
  /** The Resident's conversation; absent before creation, when there is no transcript to preview. */
  residentId?: string;
  page?: "general" | "messages" | "voice" | "context" | "instructions" | "heartbeat";
}

/** Mirror the store limits; the daemon enforces them. */
export const PROMPT_LIMIT = 64 * 1024;
export const VOICE_INSTRUCTIONS_LIMIT = 8 * 1024;

/** Mirrors the store limit on foldTargetTokens. */
export const FOLD_TARGET_MAX = 16_000;

const sizes: { key: "budgetTokens" | "tailTokens" | "segmentTokens" | "mergeFanIn"; label: string }[] = [
  { key: "budgetTokens", label: "Context budget" },
  { key: "tailTokens", label: "Verbatim tail" },
  { key: "segmentTokens", label: "Segment size" },
  { key: "mergeFanIn", label: "Folds per merge" },
];

/**
 * foldConflict mirrors the daemon's rule for an existing Resident: the byte limit
 * may change only while the fold target is 0 both before and after the save.
 */
export function foldConflict(saved: ResidentSettings, draft: ResidentSettings): boolean {
  return draft.foldTokens !== saved.foldTokens && (saved.foldTargetTokens !== 0 || draft.foldTargetTokens !== 0);
}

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
  voice: string;
  error: string;
}

/**
 * usePreview returns the Instructions block and the voice call instructions for
 * settings. The view's texts are exact for the view's settings; any other draft is rendered by a daemon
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
        (v) => live && setPreview({ key, text: v.instructions, voice: v.voiceCallInstructions, error: "" }),
        (err: ApiError) => live && !bridge.isStale(err) && setPreview({ key, text: "", voice: "", error: err?.message ?? String(err) }),
      );
    }, 250);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [profileId, view.revision, key, own]);
  if (own) {
    return { key, text: view.instructions, voice: view.voiceCallInstructions, error: "" };
  }
  return preview?.key === key ? preview : null;
}

/** Transcript reads the starting transcript of a call started now, each time the preview opens. */
function Transcript({ profileId, residentId }: { profileId: string; residentId: string }) {
  const [preview, setPreview] = useState<ResidentVoicePreview | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    bridge.ResidentVoicePreview(profileId, residentId).then(
      (p) => live && setPreview(p),
      (err: ApiError) => live && !bridge.isStale(err) && setError(err?.message ?? String(err)),
    );
    return () => {
      live = false;
    };
  }, [profileId, residentId]);
  if (error) {
    return (
      <p class="as-note err" role="alert">
        {error}
      </p>
    );
  }
  if (!preview) {
    return (
      <p class="as-note" role="status">
        Reading the chat…
      </p>
    );
  }
  if (!preview.input.length) {
    return <p class="as-note">A call started now begins with no earlier chat.</p>;
  }
  return (
    <>
      <p class="as-note">
        {preview.messages.toLocaleString("en-US")} messages, {preview.bytes.toLocaleString("en-US")} bytes of text, oldest first.
      </p>
      <ol class="rf-preview rf-transcript" aria-label="Transcript preview">
        {preview.input.map((m, i) => (
          <li key={i}>
            <b>{m.role === "user" ? "You" : "Resident"}</b> {m.text}
          </li>
        ))}
      </ol>
    </>
  );
}

function VoiceCalls({ profileId, residentId, settings, set, preview, disabled }: { profileId: string; residentId?: string; settings: ResidentSettings; set: (patch: Partial<ResidentSettings>) => void; preview: Preview | null; disabled: boolean }) {
  const [open, setOpen] = useState(false);
  const used = bytes(settings.voiceInstructions);
  return (
    <section class="as-sec" aria-label="Voice calls">
      <header class="as-sec-h">
        <h3 class="t1">Voice calls</h3>
      </header>
      <p class="as-note">
        While the Resident is on, you can talk with it by voice. A separate voice model holds the call and hands your requests to the Resident, which may answer later in chat or not at all. Your voice, the
        instructions and the starting transcript below are sent to OpenAI.
      </p>
      <p class="as-note">
        Ending the call or turning the Resident off closes it from the window that holds it. Stead itself cannot end a connected call: if that window misses the change, the call can go on until you end
        it, but nothing more from it reaches the Resident. Text already sent to OpenAI cannot be recalled.
      </p>
      <label class="as-label" for="rf-voice">
        Voice instructions
      </label>
      <p class="as-note">Personal style for calls, such as pace, tone or language. This is not memory. Applies from the next call; a call in progress keeps the instructions it started with.</p>
      <textarea
        id="rf-voice"
        class="field rf-prompt"
        rows={4}
        value={settings.voiceInstructions}
        disabled={disabled}
        spellcheck
        onInput={(e) => set({ voiceInstructions: (e.target as HTMLTextAreaElement).value })}
      />
      <p class={used > VOICE_INSTRUCTIONS_LIMIT ? "as-note err" : "as-note"}>
        {used.toLocaleString("en-US")} of {VOICE_INSTRUCTIONS_LIMIT.toLocaleString("en-US")} bytes
      </p>
      <details onToggle={(e) => setOpen((e.currentTarget as HTMLDetailsElement).open)}>
        <summary>Preview</summary>
        <p class="as-note">As of now: what a call started now would send. It can differ when the call starts if the chat or the settings change.</p>
        <p class="as-label">Instructions</p>
        {preview === null ? (
          <p class="as-note" role="status">
            Updating the preview…
          </p>
        ) : preview.error ? (
          <p class="as-note err" role="alert">
            {preview.error}
          </p>
        ) : (
          <pre class="rf-preview" aria-label="Voice instructions preview">
            {preview.voice}
          </pre>
        )}
        <p class="as-label">Starting transcript</p>
        {!residentId ? <p class="as-note">The first call begins with no earlier chat.</p> : open && <Transcript profileId={profileId} residentId={residentId} />}
      </details>
    </section>
  );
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

/** Suggested on explicit opt-in only: about six idle hours a day. */
export const PREWARM_SUGGESTED = { prewarmDailyLimit: 8, prewarmMinutes: 45 } as const;
/** Mirrors the store limit: one request every 40 minutes covers a whole day. */
export const PREWARM_DAILY_MAX = 36;

const pick = (s: ResidentSettings) => ({ prewarmDailyLimit: s.prewarmDailyLimit, prewarmMinutes: s.prewarmMinutes });

const routeNote: Record<Exclude<ResidentSettingsView["prewarm"], "available">, [string, string]> = {
  unsupported: [
    "Unavailable",
    "Stead supports cache maintenance only for Opus 5.5 or Opus 5.6 with a stored subscription login, not for this Resident's current model and settings. Nothing is sent to keep the cache.",
  ],
  retention_required: [
    "Needs one-hour cache retention",
    'Cache maintenance works on this route only with one-hour prompt cache retention (cacheRetention "long" in the Stead configuration). Nothing is sent until then.',
  ],
};

/**
 * WholeNumber applies only whole numbers in 0..max. Other text, including an empty field
 * while retyping, stays on screen without changing the draft until it is valid or the field
 * loses focus.
 */
function WholeNumber(props: { id: string; max: number; value: number; disabled: boolean; onChange: (n: number) => void }) {
  const [text, setText] = useState(String(props.value));
  useEffect(() => setText((t) => (Number(t) === props.value && t.trim() !== "" ? t : String(props.value))), [props.value]);
  const valid = (s: string) => s.trim() !== "" && Number.isInteger(Number(s)) && Number(s) >= 0 && Number(s) <= props.max;
  return (
    <>
      <input
        id={props.id}
        class="field-input"
        type="number"
        min={0}
        max={props.max}
        step={1}
        value={text}
        disabled={props.disabled}
        onInput={(e) => {
          const s = (e.target as HTMLInputElement).value;
          setText(s);
          if (valid(s)) props.onChange(Number(s));
        }}
        onFocusOut={() => setText(String(props.value))}
      />
      {!valid(text) && <p class="as-note err">Enter a whole number from 0 to {props.max}; {props.value} stays until then.</p>}
    </>
  );
}

/**
 * Folds sets the fold target and, while it is 0, the byte limit. A positive target
 * keeps the byte limit unchanged and hides it, unless this draft edited it.
 */
function Folds({ view, settings, set, disabled, short }: { short?: boolean; view: ResidentSettingsView; settings: ResidentSettings; set: (patch: Partial<ResidentSettings>) => void; disabled: boolean }) {
  const units = view.units ?? {};
  const edited = settings.foldTokens !== view.settings.foldTokens;
  return (
    <div class="rf-sizes rf-folds">
      <div class="rf-size">
        <label class="as-label" for="rf-foldTargetTokens">
          Fold target
        </label>
        <WholeNumber id="rf-foldTargetTokens" max={FOLD_TARGET_MAX} value={settings.foldTargetTokens} disabled={disabled} onChange={(n) => set({ foldTargetTokens: n })} />
        {!short && units.foldTargetTokens && <p class="as-note">{units.foldTargetTokens}</p>}
        <p class="as-note">Estimated tokens each new fold aims for, below the segment size; thin material gets less. 0 caps folds by the byte limit instead.</p>
      </div>
      {settings.foldTargetTokens === 0 || edited ? (
        <div class="rf-size">
          <label class="as-label" for="rf-foldTokens">
            Fold byte limit
          </label>
          <input
            id="rf-foldTokens"
            class="field-input"
            type="number"
            min={1}
            step={1}
            value={settings.foldTokens}
            disabled={disabled}
            onInput={(e) => set({ foldTokens: parseInt((e.target as HTMLInputElement).value, 10) || 0 })}
          />
          {!short && units.foldTokens && <p class="as-note">{units.foldTokens}</p>}
          <p class="as-note">Hard limit in UTF-8 bytes while the target is 0; a longer fold is rejected.</p>
        </div>
      ) : (
        <p class="as-note rf-dormant">
          With a target, the byte limit of {settings.foldTokens.toLocaleString("en-US")} bytes is kept but unused; a target of 0 applies it again.
        </p>
      )}
      {view.mode !== "absent" && foldConflict(view.settings, settings) && (
        <p class="as-note err" role="alert">
          Change the byte limit only while the target is 0 and stays 0, and save a target change separately. Restore one of them to save.
        </p>
      )}
    </div>
  );
}

/**
 * CacheMaintenance offers the owner's allowance only on an available route.
 * Elsewhere it only explains why, and lets the owner clear an allowance
 * granted earlier; before creation there is no route to offer.
 */
function CacheMaintenance({ view, settings, set, disabled }: { view: ResidentSettingsView; settings: ResidentSettings; set: (patch: Partial<ResidentSettings>) => void; disabled: boolean }) {
  const units = view.units ?? {};
  const off = { prewarmDailyLimit: 0, prewarmMinutes: 0 };
  const saved = view.settings.prewarmDailyLimit > 0 || view.settings.prewarmMinutes > 0;
  const drafted = settings.prewarmDailyLimit > 0 || settings.prewarmMinutes > 0;
  const heading = <p class="as-label rf-prewarm-h">Cache maintenance</p>;
  if (view.mode === "absent") {
    return (
      <>
        {heading}
        <p class="as-note">You can set up cache maintenance once the Resident exists and its model is chosen. Until you do, nothing is sent.</p>
      </>
    );
  }
  if (view.prewarm !== "available") {
    const [label, note] = routeNote[view.prewarm];
    return (
      <>
        {heading}
        <p class="as-note">
          <strong>{label}.</strong> {note}
        </p>
        {drafted ? (
          <div class="rf-prewarm">
            <p class="as-note">
              {saved && canon(pick(settings)) === canon(pick(view.settings)) ? "Your earlier allowance" : "This draft holds an allowance"} of {settings.prewarmDailyLimit} requests a day
              {settings.prewarmMinutes > 0 ? ` after ${settings.prewarmMinutes} idle minutes` : ", paused"}. It sends nothing while unavailable. Clear it so it cannot start again later.
            </p>
            <Button disabled={disabled} onClick={() => set(off)}>
              Clear allowance
            </Button>
          </div>
        ) : (
          saved && <p class="as-note">Your allowance is cleared in this draft. Save settings to apply.</p>
        )}
      </>
    );
  }
  const allowed = settings.prewarmDailyLimit > 0;
  return (
    <>
      {heading}
      <p class="as-note">
        While the Resident is idle, Stead can ask the provider to keep this conversation's prompt cache so the next run may read it instead of writing it again. Stead resends the last eligible request to the same provider. It generates no text or tool calls, but it can use quota for a cache read or, if the cache expired, a cache write.
        Savings are not guaranteed. A miss or error stops maintenance until another eligible turn. Nothing is sent unless you allow it here.
      </p>
      <p class="as-note">
        Only Opus 5.5 or Opus 5.6 with a stored subscription login is supported. If that login is missing or changes, maintenance pauses until another eligible turn; it never falls back to an API key. Available
        here means the model and cache retention qualify; Stead checks the login only when it is about to send a request.
      </p>
      <Check
        id="rf-prewarm"
        label="Allow cache maintenance"
        checked={allowed}
        disabled={disabled}
        onChange={(v) => set(v ? PREWARM_SUGGESTED : off)}
        help={`Allowing fills in a suggestion you can change before saving: one request after ${PREWARM_SUGGESTED.prewarmMinutes} idle minutes, at most ${PREWARM_SUGGESTED.prewarmDailyLimit} a day (about six idle hours). Up to ${PREWARM_DAILY_MAX} a day covers a whole idle day.`}
      />
      {allowed && (
        <div class="rf-sizes">
          <div class="rf-size">
            <label class="as-label" for="rf-prewarmDailyLimit">
              Requests per UTC day
            </label>
            <WholeNumber id="rf-prewarmDailyLimit" max={PREWARM_DAILY_MAX} value={settings.prewarmDailyLimit} disabled={disabled} onChange={(n) => set(n === 0 ? off : { prewarmDailyLimit: n })} />
            {units.prewarmDailyLimit && <p class="as-note">{units.prewarmDailyLimit}</p>}
            <p class="as-note">Your limit; the Resident cannot change it. 0 turns maintenance off.</p>
          </div>
          <div class="rf-size">
            <label class="as-label" for="rf-prewarmMinutes">
              Idle minutes before a request
            </label>
            <WholeNumber id="rf-prewarmMinutes" max={50} value={settings.prewarmMinutes} disabled={disabled} onChange={(n) => set({ prewarmMinutes: n })} />
            {units.prewarmMinutes && <p class="as-note">{units.prewarmMinutes}</p>}
            <p class="as-note">40 to 50, or 0 to pause. Within your limit, the Resident may change this, pause and resume.</p>
          </div>
        </div>
      )}
      {allowed && settings.prewarmMinutes === 0 && (
        <p class="as-note" role="status">
          Paused: no request is sent. You or the Resident can resume by setting 40 to 50 minutes; the daily limit stays yours.
        </p>
      )}
    </>
  );
}

export function ResidentFields({ profileId, view, settings, onChange, disabled, residentId, page }: ResidentFieldsProps) {
  const set = (patch: Partial<ResidentSettings>) => onChange({ ...settings, ...patch });
  const preview = usePreview(profileId, view, settings);
  const promptBytes = bytes(settings.prompt);
  const slack = view.slackEnabled || settings.slack.dm || settings.slack.mentions;
  const units = view.units ?? {};

  return (
    <div class="rf">
      <section class="as-sec" aria-label="Resident prompt" hidden={!!page && page !== "general"}>
        <header class="as-sec-h">
          <h3 class="t1"><label for="rf-prompt">Resident prompt</label></h3>
        </header>
        <p class="as-note">
          Describe the character and principles you want this agent to keep. Stead adds tool and environment instructions.
        </p>
        <textarea
          id="rf-prompt"
          class="field rf-prompt"
          rows={4}
          placeholder="For example: Be direct, explain trade-offs and tell me when you disagree."
          value={settings.prompt}
          disabled={disabled}
          spellcheck
          onInput={(e) => set({ prompt: (e.target as HTMLTextAreaElement).value })}
        />
        <p class={promptBytes > PROMPT_LIMIT ? "as-note err" : "as-note"}>
          {promptBytes.toLocaleString("en-US")} of {PROMPT_LIMIT.toLocaleString("en-US")} bytes
        </p>
        <p class="as-note">The Resident also reads the agent&apos;s Instructions.</p>
      </section>

      <div hidden={!!page && page !== "voice"}>
        <VoiceCalls profileId={profileId} residentId={residentId} settings={settings} set={set} preview={preview} disabled={disabled} />
      </div>

      <section class="as-sec" aria-label="Communication" hidden={!!page && page !== "messages"}>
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

      <section class="as-sec" aria-label="Agreement" hidden={!!page && page !== "messages"}>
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

      <FieldSection heading="Context and cache" hidden={!!page && page !== "context"} expanded={!!page}>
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
              {!page && units[key] && <p class="as-note">{units[key]}</p>}
            </div>
          ))}
        </div>
        <Folds short={!!page} view={view} settings={settings} set={set} disabled={disabled} />
        {page && <details class="rs-units">
          <summary>How these limits work</summary>
          {sizes.map(({ key, label }) => units[key] && <p class="as-note" key={key}><b>{label}</b> · {units[key]}</p>)}
          {units.foldTargetTokens && <p class="as-note"><b>Fold target</b> · {units.foldTargetTokens}</p>}
          {units.foldTokens && <p class="as-note"><b>Fold byte limit</b> · {units.foldTokens}</p>}
        </details>}
        <CacheMaintenance view={view} settings={settings} set={set} disabled={disabled} />
      </FieldSection>

      <FieldSection heading="Instructions and preview" hidden={!!page && page !== "instructions"} expanded={!!page}>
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
      </FieldSection>
      {!page && view.applies && <p class="as-note rf-applies">{view.applies}</p>}
    </div>
  );
}

function FieldSection({ heading: title, hidden, expanded, children }: { heading: string; hidden: boolean; expanded: boolean; children: ComponentChildren }) {
  return expanded ? (
    <section class="as-sec" hidden={hidden} aria-label={title}>
      <header class="as-sec-h"><h3>{title}</h3></header>
      {children}
    </section>
  ) : (
    <details class="as-sec"><summary>{title}</summary>{children}</details>
  );
}
