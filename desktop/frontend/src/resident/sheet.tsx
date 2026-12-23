// The Resident sheet: create a Resident (absent) or manage an existing one:
// mode with explicit confirmation, model, settings with a revision check and
// the heartbeat. Opening it changes nothing; every change is an owner action.
import { useEffect, useRef, useState } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import type { ApiError, CatalogModel, ModelSelection, Resident, ResidentSettings, ResidentSettingsView } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID } from "../composer/receipts";
import { commit, loadCatalog, type Attempt } from "../picker/state";
import { listCreated, selectConversation } from "../shell/data";
import { activeStore, isCurrent, profiles, profileStore, targets } from "../state/profile";
import { Badge, Button, Icon, Pill, Sheet } from "../ui";
import { foldConflict, ResidentFields } from "./fields";
import { ResidentHeartbeatControls } from "./heartbeat";
import { openResidentBoard } from "./open";
import "./sheet.css";

/** The providers a Resident may use: API providers only. */
export const residentProviders = ["anthropic", "openai-codex"];

const pages = [
  ["general", "General", "sliders"],
  ["messages", "Communication", "message"],
  ["voice", "Voice calls", "mic"],
  ["context", "Context & cache", "layers"],
  ["instructions", "Instructions", "fileText"],
  ["heartbeat", "Heartbeats", "activity"],
] as const;

type Page = (typeof pages)[number][0];

const continuity = "This model talks with you and writes this conversation's memories; keeping one model keeps a familiar voice. Stead never switches it on failure.";
const stale = (err: ApiError) => err.code === "conflict" || err.code === "stale_target";
const message = (err: unknown) => (err as ApiError).message ?? String(err);

type Flat = Record<string, unknown>;

/** flatten maps each leaf setting to its dotted path (slack.dm, instructions.recall, prompt). */
function flatten(value: object, prefix = "", out: Flat = {}): Flat {
  for (const [k, v] of Object.entries(value)) {
    if (v && typeof v === "object") flatten(v, `${prefix}${k}.`, out);
    else out[prefix + k] = v;
  }
  return out;
}

/** edits are the leaves of draft that differ from from. */
export function edits(from: ResidentSettings, draft: ResidentSettings): Flat {
  const a = flatten(from);
  return Object.fromEntries(Object.entries(flatten(draft)).filter(([k, v]) => a[k] !== v));
}

/** applyEdits writes the edited leaves onto settings. */
export function applyEdits(settings: ResidentSettings, changed: Flat): ResidentSettings {
  const next = structuredClone(settings);
  for (const [path, v] of Object.entries(changed)) {
    const keys = path.split(".");
    let at = next as unknown as Record<string, unknown>;
    for (const k of keys.slice(0, -1)) at = at[k] as Record<string, unknown>;
    at[keys[keys.length - 1]] = v;
  }
  return next;
}

const slackEdit = (path: string) => path.startsWith("slack.");
const prewarmEdit = (path: string) => path.startsWith("prewarm");

const prewarmOff = (s: ResidentSettings) => s.prewarmDailyLimit === 0 && s.prewarmMinutes === 0;

/**
 * holdPrewarm discards an unsaved allowance change, other than clearing it, once the route
 * is no longer available: the fields no longer offer it, so it must not ride along on a save.
 * It returns null when nothing is discarded.
 */
export function holdPrewarm(view: ResidentSettingsView, saved: ResidentSettings, draft: ResidentSettings): ResidentSettings | null {
  if (view.prewarm === "available" || prewarmOff(draft) || !Object.keys(edits(saved, draft)).some(prewarmEdit)) return null;
  return { ...draft, prewarmDailyLimit: saved.prewarmDailyLimit, prewarmMinutes: saved.prewarmMinutes };
}

const heldNote = "Cache maintenance is not available for the Resident's current route, so your unsaved change to its allowance was discarded. Clearing it is still possible.";

interface Base {
  revision: string;
  epoch: number;
  settings: ResidentSettings;
}

/** Confirm is the transition the owner is confirming, bound to the state they saw. */
interface Confirm {
  id: string;
  epoch: number;
  from: Resident["mode"];
  to: "on" | "off";
}

export function ResidentSheet({ profileId, onClose }: { profileId: string; onClose: () => void }) {
  const [store] = useState(() => profileStore(profileId));
  const [loaded, setLoaded] = useState(false);
  const [resident, setResident] = useState<Resident | null>(null);
  /** The newest settings the daemon reported. */
  const [latest, setLatest] = useState<ResidentSettingsView | null>(null);
  /** What the draft was based on; a save names its revision. */
  const [base, setBase] = useState<Base | null>(null);
  const [draft, setDraft] = useState<ResidentSettings | null>(null);
  const [current, setCurrent] = useState<ModelSelection | null>(null);
  const [error, setError] = useState("");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState<Confirm | null>(null);
  const [page, setPage] = useState<Page>("general");
  const scroll = useRef<HTMLDivElement>(null);
  const [creating, setCreating] = useState(false);
  const alive = useRef(true);
  const seq = useRef(0);
  const dirty = useRef(false);
  dirty.current = !!(draft && base && Object.keys(edits(base.settings, draft)).length > 0);
  const edited = useRef({ base, draft });
  edited.current = { base, draft };
  const confirmStale = !!(confirming && (confirming.id !== resident?.id || confirming.epoch !== resident.epoch || confirming.from !== resident.mode));
  useEffect(() => {
    if (confirmStale) {
      setConfirming(null);
      setError("The Resident changed while you were confirming. Review its state and confirm again.");
    }
  }, [confirmStale]);

  async function reload() {
    const n = ++seq.current;
    try {
      const [r, view] = await Promise.all([bridge.Resident(profileId), bridge.ResidentSettings(profileId)]);
      const model = r ? (await bridge.Model(profileId, r.id)).effective : null;
      if (!alive.current || n !== seq.current || !isCurrent(store)) return;
      setResident(r);
      setLatest(view);
      setCurrent(model);
      if (!dirty.current) {
        setBase({ revision: view.revision, epoch: view.epoch, settings: view.settings });
        setDraft(view.settings);
      } else {
        const held = holdPrewarm(view, edited.current.base!.settings, edited.current.draft!);
        if (held) {
          setDraft(held);
          setError(heldNote);
        }
      }
      setLoaded(true);
    } catch (err) {
      if (alive.current && n === seq.current) setError(message(err));
    }
  }

  useEffect(() => {
    void reload();
    const off = onUpdate((envelope) => {
      if (!targets(store, envelope)) return;
      const kind = envelope.event?.kind;
      if (kind === "resident.changed" || kind === "resync" || envelope.state === "connected") void reload();
    });
    return () => {
      alive.current = false;
      off();
    };
  }, []);

  if (!loaded || !latest || !base || !draft) {
    return (
      <Sheet title="Resident" onClose={onClose} class="resident-sheet">
        {error ? <p class="error">{error}</p> : <p class="muted">Loading…</p>}
      </Sheet>
    );
  }
  // A create in flight keeps its form even when resident.changed arrives before the receipt.
  if (!resident || creating) {
    return (
      <CreateResident profileId={profileId} view={latest} draft={draft} setDraft={setDraft} onCreating={setCreating} onExists={reload} onClose={onClose} />
    );
  }

  const on = resident.mode === "on";
  const outdated = dirty.current && latest.revision !== base.revision;

  async function save() {
    setBusy(true);
    setError("");
    setNote("");
    try {
      const view = await bridge.ResidentSave(profileId, { revision: base!.revision, settings: draft!, preview: false });
      if (!alive.current) return;
      setLatest(view);
      setBase({ revision: view.revision, epoch: view.epoch, settings: view.settings });
      setDraft(view.settings);
      setNote("Saved. " + view.applies);
    } catch (err) {
      if (!alive.current) return;
      setError(stale(err as ApiError) ? "The settings changed elsewhere. Your changes are kept; review the newest settings before saving." : message(err));
      await reload();
    } finally {
      if (alive.current) setBusy(false);
    }
  }

  async function switchMode(c: Confirm) {
    setBusy(true);
    setError("");
    try {
      setResident(await bridge.ResidentMode(profileId, { id: c.id, epoch: c.epoch, mode: c.to, confirm: true }));
      setConfirming(null);
    } catch (err) {
      // A lost reply is not repeated: the newest status shows what happened.
      if (alive.current) {
        setError(stale(err as ApiError) ? "The Resident changed elsewhere. Review its state and try again." : message(err));
        setConfirming(null);
      }
    } finally {
      if (alive.current) setBusy(false);
    }
    await reload();
  }

  const confirm = (to: "on" | "off") => {
    setError("");
    setConfirming({ id: resident.id, epoch: resident.epoch, from: resident.mode, to });
  };
  /**
   * keep rebases the owner's own edits onto the newest settings. Slack routing from an earlier
   * epoch is dropped, and so are cache maintenance edits once that allowance changed elsewhere:
   * a stale edit must not restore an allowance that was revoked or paused since.
   */
  const keep = () => {
    const mine = edits(base.settings, draft);
    const slack = latest.epoch !== base.epoch ? Object.keys(mine).filter(slackEdit) : [];
    const moved = Object.keys(edits(base.settings, latest.settings)).some(prewarmEdit);
    const prewarm = moved ? Object.keys(mine).filter(prewarmEdit) : [];
    for (const k of [...slack, ...prewarm]) delete mine[k];
    setBase({ revision: latest.revision, epoch: latest.epoch, settings: latest.settings });
    const rebased = applyEdits(latest.settings, mine);
    const held = holdPrewarm(latest, latest.settings, rebased);
    setDraft(held ?? rebased);
    const notes = [
      slack.length ? "Your Slack routing changes were made before the Resident was turned off and on again; they were dropped. Set them again if you still want them." : "",
      prewarm.length ? "Cache maintenance changed elsewhere while you were editing; your changes to it were dropped. Review the current allowance and set it again if you still want it." : "",
      held ? heldNote : "",
    ];
    setError(notes.filter(Boolean).join(" "));
  };
  return (
    <Sheet title="Resident" onClose={onClose} class="resident-sheet rs-settings">
      <div class="rs-layout">
        <nav class="rs-nav" aria-label="Resident settings">
          {pages.map(([key, title, icon]) => (
            <button type="button" key={key} aria-current={page === key ? "page" : undefined}
              onClick={(event) => {
                if (page === key) return;
                setConfirming(null);
                setPage(key);
                if (scroll.current) scroll.current.scrollTop = 0;
                event.currentTarget.scrollIntoView?.({ block: "nearest", inline: "nearest" });
              }}>
              <Icon name={icon} /><span>{title}</span>
            </button>
          ))}
        </nav>
        <div class="rs-content" ref={scroll}>
          <div hidden={page !== "general"}>
            <section class="resident-mode" aria-label="Mode">
              <div class="rs-heading">
                <h3>Resident mode</h3>
                <ModeLabel resident={resident} />
              </div>
              {resident.mode === "stopping" && (
                <p class="muted">{resident.finishing ? "Waiting for the current run to end safely." : "Finishing the switch to off."}</p>
              )}
              {resident.error && <p class="error">{resident.error}</p>}
              {confirming?.to === "off" && (
                <div class="resident-confirm" role="group" aria-label="Turn off">
                  <p>Turning off closes new input, background work and heartbeats. A run in progress finishes safely first; until then the Resident shows Stopping.</p>
                  <p>While off, its chat and history stay readable and nothing is written to it. History is kept.</p>
                  <p>
                    If Slack direct messages or @mentions are routed to the Resident, that routing is cleared: new ones go to ordinary Stead and may get ordinary replies. A backup of the
                    routing settings is saved first. Turning on again does not restore it automatically.
                  </p>
                  <div class="sheet-actions">
                    <Button onClick={() => setConfirming(null)}>Cancel</Button>
                    <Button variant="primary" disabled={busy} onClick={() => void switchMode(confirming)}>
                      Turn off
                    </Button>
                  </div>
                </div>
              )}
              {confirming?.to === "on" && (
                <div class="resident-confirm" role="group" aria-label="Turn on">
                  <p>Turning on starts no run, writes no message and replays nothing that arrived while off. Background folding resumes. Enabled heartbeats resume at their next scheduled time. Both can use provider quota.</p>
                  <p>Slack routing is not restored automatically; new Slack messages keep going to ordinary Stead until you route them here again.</p>
                  <div class="sheet-actions">
                    <Button onClick={() => setConfirming(null)}>Cancel</Button>
                    <Button variant="primary" disabled={busy} onClick={() => void switchMode(confirming)}>
                      Turn on
                    </Button>
                  </div>
                </div>
              )}
              {!confirming && (
                <div class="sheet-actions">
                  {on && <Button onClick={() => confirm("off")}>Turn off…</Button>}
                  {resident.mode === "off" && <Button onClick={() => confirm("on")}>Turn on…</Button>}
                  {resident.mode === "stopping" && resident.error && (
                    <Button disabled={busy} onClick={() => void switchMode({ id: resident.id, epoch: resident.epoch, from: resident.mode, to: "off" })}>
                      Retry turning off
                    </Button>
                  )}
                </div>
              )}
            </section>
            {!on && <p class="muted">Settings are read-only while the Resident is not on.</p>}
            <ResidentModel
              profileId={profileId}
              conversationID={resident.id}
              current={current}
              disabled={!on}
              onApplied={() => void reload()}
            />
          </div>
          <ResidentFields page={page} profileId={profileId} view={latest} settings={draft} onChange={setDraft} disabled={!on || busy} residentId={resident.id} />
          <div hidden={page !== "heartbeat"}>
            <ResidentHeartbeatControls profileId={profileId} resident={resident} disabled={!on} visible={page === "heartbeat"} />
          </div>
        </div>
      </div>
      <footer class="rs-footer">
        {outdated && (
          <div class="resident-stale" role="alert">
            <p>The settings changed elsewhere since you started editing. Keep applies only the settings you changed onto the newest ones.</p>
            <div class="sheet-actions">
              <Button
                onClick={() => {
                  setBase({ revision: latest.revision, epoch: latest.epoch, settings: latest.settings });
                  setDraft(latest.settings);
                  setError("");
                }}
              >
                Discard my changes
              </Button>
              <Button onClick={keep}>
                Keep my changes
              </Button>
            </div>
          </div>
        )}
        {error && <p class="error" role="alert">{error}</p>}
        {page !== "general" && !on && <p class="muted">Settings are read-only while the Resident is not on.</p>}
        {note && !dirty.current && <p class="muted">{note}</p>}
        {dirty.current && latest.applies && <details class="rs-when"><summary>When changes apply</summary><p class="muted">{latest.applies}</p></details>}
        <div class="sheet-actions">
          <Button onClick={() => openResidentBoard(profileId)}>Open board</Button>
          <Button
            onClick={() => {
              selectConversation(resident.id);
              onClose();
            }}
          >
            Open chat
          </Button>
          <span class="rs-dirty">{dirty.current && (foldConflict(base.settings, draft) ? "Check Context & cache" : "Unsaved changes")}</span>
          <Button variant="primary" disabled={!on || busy || !dirty.current || outdated || foldConflict(base.settings, draft)} onClick={() => void save()}>
            Save settings
          </Button>
        </div>
      </footer>
    </Sheet>
  );
}

function ModeLabel({ resident }: { resident: Resident }) {
  if (resident.mode === "stopping") {
    return (
      <Pill tone="warn" spinner>
        Stopping
      </Pill>
    );
  }
  return <Badge tone={resident.mode === "on" ? "ok" : "neutral"}>{resident.mode === "on" ? "On" : "Off"}</Badge>;
}

function useCatalog(): [CatalogModel[], string] {
  const [models, setModels] = useState<CatalogModel[]>([]);
  const [error, setError] = useState("");
  useEffect(() => {
    loadCatalog().then(
      (all) => setModels(all.filter((m) => residentProviders.includes(m.provider))),
      (err) => setError(`Model catalog unavailable: ${message(err)}`),
    );
  }, []);
  return [models, error];
}

const keyOf = (s: { provider: string; model?: string; id?: string }) => `${s.provider}/${s.model ?? s.id}`;

/** ModelChoice is a select over the API-provider models. */
/** unset labels the empty thinking choice by what the daemon does with it. */
function ModelChoice({ value, onChange, disabled, unset }: { value: ModelSelection | null; onChange: (s: ModelSelection | null) => void; disabled: boolean; unset: string }) {
  const [models, error] = useCatalog();
  const chosen = value ? models.find((m) => keyOf(m) === keyOf(value)) : undefined;
  const levels = chosen?.thinking_levels ?? [];
  return (
    <div class="field resident-model">
      <label class="form-label" for="resident-model">
        Model
      </label>
      <div class="form-row">
        <select
          id="resident-model"
          class="field-input"
          disabled={disabled}
          value={value ? keyOf(value) : ""}
          onChange={(e) => {
            const m = models.find((c) => keyOf(c) === e.currentTarget.value);
            onChange(m ? { provider: m.provider, model: m.id } : null);
          }}
        >
          <option value="">Choose a model…</option>
          {models.map((m) => (
            <option value={keyOf(m)}>{`${m.name} · ${m.provider}`}</option>
          ))}
        </select>
        {levels.length > 0 && (
          <select
            aria-label="Thinking"
            class="field-input"
            disabled={disabled}
            value={value?.thinking ?? ""}
            onChange={(e) => onChange({ ...value!, thinking: e.currentTarget.value || undefined })}
          >
            <option value="">{unset}</option>
            {levels.map((l) => (
              <option value={l}>{l}</option>
            ))}
          </select>
        )}
      </div>
      <p class="muted">{continuity}</p>
      {error && <p class="error">{error}</p>}
    </div>
  );
}

function ResidentModel(props: { profileId: string; conversationID: string; current: ModelSelection | null; disabled: boolean; onApplied: () => void }) {
  const [choice, setChoice] = useState<ModelSelection | null>(null);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const attempt = useRef<Attempt>({ key: "", requestID: "" });
  const apply = async () => {
    setBusy(true);
    const result = await commit(profileStore(props.profileId), props.conversationID, choice!, attempt.current);
    setBusy(false);
    if ("ok" in result) {
      attempt.current.key = "";
      props.onApplied();
      setChoice(null);
      setNote("Applies from the next run.");
    } else {
      setNote("unknown" in result ? "Outcome unknown. Apply again; the same request will not apply twice." : result.error.message);
    }
  };
  return (
    <section class="resident-model-section" aria-label="Model">
      <div class="rs-model-name">
        <span class="form-label">Current model</span>
        <span class="mono">{props.current ? `${props.current.provider}/${props.current.model}${props.current.thinking ? ` · ${props.current.thinking}` : ""}` : "Unknown"}</span>
      </div>
      <details class="rs-model-edit">
        <summary>Change model or effort</summary>
        <ModelChoice value={choice} onChange={setChoice} disabled={props.disabled || busy} unset="Keep current thinking" />
        <div class="sheet-actions">
          <Button disabled={props.disabled || busy || !choice} onClick={() => void apply()}>
            Change model
          </Button>
        </div>
      </details>
      {note && <p class="muted" role="status">{note}</p>}
    </section>
  );
}

function CreateResident(props: {
  profileId: string;
  view: ResidentSettingsView;
  draft: ResidentSettings;
  setDraft: (s: ResidentSettings) => void;
  onCreating: (creating: boolean) => void;
  onExists: () => Promise<void>;
  onClose: () => void;
}) {
  const { profileId, draft, onClose } = props;
  const [name, setName] = useState("Resident");
  const [model, setModel] = useState<ModelSelection | null>(null);
  /** The defaults the draft was last fitted to; the owner's edits are kept relative to them. */
  const [view, setView] = useState(props.view);
  const [fitting, setFitting] = useState(false);
  const [fitError, setFitError] = useState("");
  const fitSeq = useRef(0);
  const tailEdited = useRef(false);
  const budgetEdited = useRef(false);
  function update(settings: ResidentSettings) {
    if (settings.budgetTokens !== draft.budgetTokens) budgetEdited.current = true;
    if (settings.tailTokens !== draft.tailTokens) tailEdited.current = true;
    if (!tailEdited.current && settings.budgetTokens !== draft.budgetTokens) {
      settings = { ...settings, tailTokens: Math.round(settings.budgetTokens * 0.4) };
    }
    props.setDraft(settings);
  }
  const latest = useRef({ view, draft });
  latest.current = { view, draft };
  const [created, setCreated] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // One request id per payload: a retry after an unknown outcome cannot create twice.
  const attempt = useRef<Attempt>({ key: "", requestID: "" });
  const dismissed = useRef(false);
  useEffect(() => () => void (dismissed.current = true), []);
  const store = profileStore(profileId);

  /**
   * choose refits the defaults to a newly chosen model and keeps every field the owner edited.
   * An answer for an earlier choice is dropped; a thinking change keeps the fit.
   */
  async function choose(next: ModelSelection | null) {
    const same = !!next && !!model && keyOf(next) === keyOf(model);
    setModel(next);
    if (same) return;
    const n = ++fitSeq.current;
    setFitError("");
    setFitting(!!next);
    if (!next) return;
    try {
      const fitted = await bridge.ResidentDefaults(profileId, next.provider, next.model);
      if (dismissed.current || n !== fitSeq.current) return;
      const { view: from, draft: current } = latest.current;
      const adjusted = applyEdits(fitted.settings, edits(from.settings, current));
      if (budgetEdited.current) adjusted.budgetTokens = current.budgetTokens;
      if (tailEdited.current) adjusted.tailTokens = current.tailTokens;
      else if (budgetEdited.current) adjusted.tailTokens = Math.round(adjusted.budgetTokens * 0.4);
      props.setDraft(adjusted);
      setView(fitted);
    } catch (err) {
      if (dismissed.current || n !== fitSeq.current) return;
      setFitError(`The defaults could not be fitted to this model: ${message(err)} The sizes shown are not fitted to it.`);
    } finally {
      if (!dismissed.current && n === fitSeq.current) setFitting(false);
    }
  }

  // The agent's own model is the first choice when a Resident may use it.
  const touched = useRef(false);
  useEffect(() => {
    const own = profiles.value.find((p) => p.id === profileId)?.model;
    void loadCatalog().then(
      (all) => {
        const m = all.find((c) => residentProviders.includes(c.provider) && keyOf(c) === own);
        if (m && !touched.current && !dismissed.current) void choose({ provider: m.provider, model: m.id });
      },
      () => {}, // ModelChoice shows the failure
    );
  }, []);

  async function open(id: string) {
    try {
      await listCreated(store, id);
    } catch (err) {
      if (dismissed.current || !isCurrent(store) || activeStore.value !== store) return;
      setError(`Created the Resident, but it could not be opened: ${message(err)}`);
      return;
    }
    if (dismissed.current || !isCurrent(store) || activeStore.value !== store) return;
    selectConversation(id);
    onClose();
  }

  async function submit(e: Event) {
    e.preventDefault();
    if (busy || !model || fitting || fitError) return;
    setBusy(true);
    setError("");
    // Until a receipt names the Resident, the sheet keeps this form; afterwards only opening remains.
    let id = created;
    props.onCreating(true);
    try {
      if (created) {
        await open(created);
        return;
      }
      const payload = { name: name.trim() || "Resident", provider: model.provider, model: model.model, thinking: model.thinking, confirm_on: true as const, settings: draft };
      const key = JSON.stringify(payload);
      if (attempt.current.key !== key) {
        attempt.current = { key, requestID: bridge.requestID() };
      }
      const receipt = await bridge.ResidentCreate(profileId, attempt.current.requestID, payload);
      if (receipt.status === "pending") {
        setError("Outcome unknown. Create again to retry; the same request cannot create twice.");
        return;
      }
      if (receipt.status === "rejected" || !receipt.conversation_id) {
        attempt.current.key = "";
        setError(receipt.detail || "The daemon did not create the Resident.");
        return;
      }
      id = receipt.conversation_id;
      setCreated(id);
      await open(id);
    } catch (err) {
      const apiErr = err as ApiError;
      if (apiErr.details?.reason === "resident_exists") {
        props.onCreating(false);
        await props.onExists();
        return;
      }
      if (!keepRequestID(apiErr)) attempt.current.key = "";
      setError(keepRequestID(apiErr) ? `${apiErr.message} Create again to retry; the same request cannot create twice.` : message(err));
    } finally {
      if (!dismissed.current) {
        setBusy(false);
        if (!id) props.onCreating(false);
      }
    }
  }

  const locked = busy || !!created;
  return (
    <Sheet title="Create Resident" onClose={onClose} class="resident-sheet">
      <form class="resident-create" onSubmit={submit}>
        <p>A Resident is a long-running conversation with this agent. It has its own instructions and shares the agent’s memory. Talk here or connect Slack.</p>
        <label class="field">
          <span class="form-label">Name</span>
          <input disabled={locked} value={name} onInput={(e) => setName((e.target as HTMLInputElement).value)} autocomplete="off" spellcheck={false} />
        </label>
        <ModelChoice value={model} onChange={(m) => ((touched.current = true), void choose(m))} disabled={locked} unset="Use profile thinking setting" />
        {fitting && (
          <p class="muted" role="status">
            Fitting the context sizes to this model…
          </p>
        )}
        {fitError && <p class="error">{fitError}</p>}
        <details class="rs-more" onInvalidCapture={(e) => (e.currentTarget.open = true)}>
          <summary>More: prompt, voice calls, Slack, context</summary>
          {!fitting && !fitError && model && <p class="muted">Context sizes you have not changed are fitted to this model's context window.</p>}
          <ResidentFields profileId={profileId} view={view} settings={draft} onChange={update} disabled={locked} />
        </details>
        <p class="resident-on">
          Creating turns the Resident on. It starts no run and writes no first message. While on, Stead folds its history in the background, which uses the chosen provider's
          quota. Heartbeats run only once you schedule one.
        </p>
        {error && <p class="error">{error}</p>}
        <div class="sheet-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={busy || !model || fitting || !!fitError}>
            {created ? "Retry opening" : "Create and turn on"}
          </Button>
        </div>
      </form>
    </Sheet>
  );
}
