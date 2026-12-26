// Per-agent owner instructions section in the Agent sheet.

import { useEffect, useRef, useState } from "preact/hooks";
import type { ApiError, OwnerInstructionsView } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { isStale } from "../bridge/wails";
import type { SectionProps } from "../shell/slots";
import { announce, mutationBlock } from "../shell/state";
import { Button } from "../ui/Button";
import "./instructions.css";

const DEFAULT_MAX_CHARS = 8000;

interface CachedDraft {
  text: string;
  /** The revision the draft was started from, or null when replacing a damaged record. */
  revision: number | null;
}

/** Unsaved drafts keyed by generation:profileId so switching Agent sections keeps edits and their base revision. */
const drafts = new Map<string, CachedDraft>();

const runeCount = (s: string) => Array.from(s).length;
const formatCount = (n: number) => n.toLocaleString("en-US");
const errorMessage = (err: unknown, fallback: string) => (err as ApiError | undefined)?.message || fallback;
const isDamagedError = (err: ApiError | undefined) => err?.details?.reason === "damaged";
const isUnknownOutcome = (err: ApiError | undefined) =>
  !!(err && (err.retryable || err.code === "unavailable" || err.code === "unknown"));

/** Clear cached drafts (used by tests). */
export function clearInstructionDrafts() {
  drafts.clear();
}

export function InstructionsView({ store }: SectionProps) {
  const key = `${store.generation}:${store.profileId}`;
  const [saved, setSaved] = useState<OwnerInstructionsView | null>(null);
  const [latest, setLatest] = useState<OwnerInstructionsView | null>(null);
  const [draft, setDraftState] = useState<string>(() => drafts.get(key)?.text ?? "");
  const [damaged, setDamaged] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [status, setStatus] = useState("");
  const [saveError, setSaveError] = useState("");
  const [conflict, setConflict] = useState(false);
  const alive = useRef(true);
  const readSeq = useRef(0);

  const updateDraft = (next: string, base: OwnerInstructionsView | null, isDamaged: boolean) => {
    setDraftState(next);
    if (isDamaged) {
      if (next === "") {
        drafts.delete(key);
      } else {
        drafts.set(key, { text: next, revision: null });
      }
      return;
    }
    if (base !== null && next === base.text) {
      drafts.delete(key);
    } else if (base !== null) {
      drafts.set(key, { text: next, revision: base.revision });
    }
  };

  const applyLoaded = (view: OwnerInstructionsView, replaceDraft: boolean) => {
    setDamaged(false);
    setLoadError("");
    setSaveError("");
    setLatest(view);
    const cached = replaceDraft ? undefined : drafts.get(key);
    if (!cached) {
      drafts.delete(key);
      setSaved(view);
      setDraftState(view.text);
      setConflict(false);
      return;
    }
    if (cached.text === view.text) {
      drafts.delete(key);
      setSaved(view);
      setDraftState(view.text);
      setConflict(false);
      return;
    }
    if (cached.revision === view.revision) {
      setSaved(view);
      setDraftState(cached.text);
      setConflict(false);
      return;
    }
    // Draft was started from an older revision (or damaged state): open in conflict so nothing is silently overwritten.
    setSaved({ ...view, revision: cached.revision ?? -1 });
    setDraftState(cached.text);
    setConflict(true);
  };

  const load = async (replaceDraft: boolean) => {
    const seq = ++readSeq.current;
    setLoading(true);
    setLoadError("");
    try {
      const view = await bridge.OwnerInstructions(store.profileId);
      if (!alive.current || seq !== readSeq.current) return;
      applyLoaded(view, replaceDraft);
    } catch (err) {
      if (!alive.current || seq !== readSeq.current || isStale(err)) return;
      const apiErr = err as ApiError | undefined;
      if (isDamagedError(apiErr)) {
        setDamaged(true);
        setSaved(null);
        setLatest(null);
        setConflict(false);
        const cached = replaceDraft ? undefined : drafts.get(key);
        setDraftState(cached?.text ?? "");
      } else {
        setLoadError(errorMessage(err, "Could not load instructions."));
      }
    } finally {
      if (alive.current && seq === readSeq.current) setLoading(false);
    }
  };

  useEffect(() => {
    alive.current = true;
    void load(false);
    return () => {
      alive.current = false;
    };
  }, [key]);

  const maxChars = saved?.max_chars || latest?.max_chars || DEFAULT_MAX_CHARS;
  const count = runeCount(draft);
  const tooLong = count > maxChars;
  const dirty = damaged || (saved !== null && draft !== saved.text);
  const block = mutationBlock.value;
  const canSave = (damaged || saved !== null) && dirty && !tooLong && !saving && !block && !conflict;

  const onInput = (value: string) => {
    updateDraft(value, saved, damaged);
    setStatus("");
    setSaveError("");
  };

  const clearDraftIfMatching = (sentText: string) => {
    if (drafts.get(key)?.text === sentText) {
      drafts.delete(key);
    }
  };

  const save = async () => {
    if (!canSave) return;
    const sentText = draft;
    const sentRevision = saved?.revision ?? 0;
    const replacing = damaged;
    const seq = ++readSeq.current;
    setSaving(true);
    setStatus("Saving…");
    setSaveError("");
    setConflict(false);
    try {
      const next = await bridge.SaveOwnerInstructions(
        store.profileId,
        replacing ? { text: sentText, revision: 0, replace_damaged: true } : { text: sentText, revision: sentRevision },
      );
      clearDraftIfMatching(sentText);
      if (!alive.current || seq !== readSeq.current) return;
      setDamaged(false);
      setSaved(next);
      setLatest(next);
      setDraftState(next.text);
      setStatus("Saved. Applies from the next run.");
      announce("Instructions saved");
    } catch (err) {
      if (isStale(err)) return;
      const apiErr = err as ApiError | undefined;
      if (isUnknownOutcome(apiErr)) {
        if (alive.current && seq === readSeq.current) {
          setStatus("Outcome unknown. Checking what is saved…");
        }
        try {
          const fresh = await bridge.OwnerInstructions(store.profileId);
          if (fresh.text === sentText) {
            clearDraftIfMatching(sentText);
          }
          if (!alive.current || seq !== readSeq.current) return;
          if (fresh.text === sentText) {
            setDamaged(false);
            setSaved(fresh);
            setLatest(fresh);
            setDraftState(fresh.text);
            setConflict(false);
            setStatus("Saved. Applies from the next run.");
            announce("Instructions saved");
          } else if (replacing || fresh.revision !== sentRevision) {
            setDamaged(false);
            setLatest(fresh);
            setConflict(true);
            setStatus("");
          } else {
            setSaved(fresh);
            setLatest(fresh);
            setStatus("The save did not reach Stead. Your draft is kept.");
          }
        } catch (readErr) {
          if (!alive.current || seq !== readSeq.current || isStale(readErr)) return;
          setStatus("Outcome unknown. Stead could not be reached to check what is saved; your draft is kept.");
        }
      } else if (apiErr?.code === "conflict") {
        if (!alive.current || seq !== readSeq.current) return;
        setStatus("");
        setConflict(true);
        try {
          const fresh = await bridge.OwnerInstructions(store.profileId);
          if (alive.current && seq === readSeq.current) {
            setDamaged(false);
            setLatest(fresh);
          }
        } catch {
          // Keep conflict state; user can still retry or load.
        }
      } else {
        if (!alive.current || seq !== readSeq.current) return;
        setStatus("");
        setSaveError(errorMessage(err, "Could not save instructions."));
      }
    } finally {
      if (alive.current && seq === readSeq.current) setSaving(false);
    }
  };

  const loadSavedText = async () => {
    setStatus("");
    setSaveError("");
    setConflict(false);
    if (latest) {
      drafts.delete(key);
      setSaved(latest);
      setDraftState(latest.text);
      return;
    }
    await load(true);
  };

  const keepMyDraft = () => {
    if (!latest) {
      void load(false);
      return;
    }
    setSaved(latest);
    setConflict(false);
    setSaveError("");
    setStatus("");
    if (draft === latest.text) {
      drafts.delete(key);
    } else {
      drafts.set(key, { text: draft, revision: latest.revision });
    }
  };

  return (
    <section class="as-sec" aria-label="Instructions">
      <header class="as-sec-h">
        <h3 class="t1">Instructions</h3>
      </header>
      <p class="as-note">
        Your own part of the system prompt. Every conversation of this agent reads it, and so does every subagent it starts, even one without memory.
      </p>
      {loading && saved === null && !damaged ? (
        <p class="as-note" role="status">Loading instructions…</p>
      ) : loadError && saved === null && !damaged ? (
        <div class="inst-conflict" role="alert">
          <p class="as-note err">Could not load instructions: {loadError}</p>
          <div class="inst-conflict-acts">
            <Button size="sm" onClick={() => void load(false)}>Retry</Button>
          </div>
        </div>
      ) : (
        <>
          {damaged && (
            <div class="inst-conflict" role="alert">
              <p class="as-note err">
                The stored instructions record is damaged. Every run of this agent fails until you replace it below.
              </p>
            </div>
          )}
          <textarea
            id="owner-instructions-text"
            class="field inst-text"
            aria-label="Instructions"
            rows={9}
            value={draft}
            disabled={saving}
            onInput={(e) => onInput(e.currentTarget.value)}
          />
          <p class={`as-note${tooLong ? " err" : ""}`} aria-live="polite">
            {formatCount(count)} of {formatCount(maxChars)} characters
          </p>
          {tooLong && (
            <p class="as-note err" role="alert">
              Instructions must be at most {formatCount(maxChars)} characters.
            </p>
          )}
          {conflict && (
            <div class="inst-conflict" role="alert">
              <p class="as-note err">This text was changed in another window. Your draft is kept.</p>
              {latest !== null && (
                <>
                  <p class="as-note">Saved text:</p>
                  <pre class="inst-saved">{latest.text || "(empty)"}</pre>
                </>
              )}
              <div class="inst-conflict-acts">
                <Button size="sm" variant="primary" onClick={keepMyDraft}>Keep my draft</Button>
                <Button size="sm" onClick={() => void loadSavedText()}>Load the saved text</Button>
              </div>
            </div>
          )}
          {!conflict && saveError && (
            <p class="as-note err" role="alert">{saveError}</p>
          )}
          <div class="inst-actions">
            <Button variant="primary" disabled={!canSave} tip={block || undefined} onClick={() => void save()}>
              {saving ? "Saving…" : damaged ? "Replace the damaged text" : "Save"}
            </Button>
          </div>
          <p class="as-note">
            Applies from the next run. The agent has no command to change this text; what it learns itself stays in Memory.
          </p>
          {status && (
            <p class="as-note" role="status">{status}</p>
          )}
        </>
      )}
    </section>
  );
}
