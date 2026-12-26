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

/** Unsaved drafts keyed by generation:profileId so switching Agent sections keeps edits. */
const drafts = new Map<string, string>();

const runeCount = (s: string) => Array.from(s).length;

const formatCount = (n: number) => n.toLocaleString("en-US");

const errorMessage = (err: unknown, fallback: string) =>
  (err as ApiError | undefined)?.message || fallback;

/** Clear cached drafts (used by tests). */
export function clearInstructionDrafts() {
  drafts.clear();
}

export function InstructionsView({ store }: SectionProps) {
  const key = `${store.generation}:${store.profileId}`;
  const [saved, setSaved] = useState<OwnerInstructionsView | null>(null);
  const [latest, setLatest] = useState<OwnerInstructionsView | null>(null);
  const [draft, setDraftState] = useState<string>(() => drafts.get(key) ?? "");
  const [loadError, setLoadError] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [status, setStatus] = useState("");
  const [saveError, setSaveError] = useState("");
  const [conflict, setConflict] = useState(false);
  const alive = useRef(true);

  const setDraft = (next: string, baseText?: string) => {
    setDraftState(next);
    const compare = baseText ?? saved?.text;
    if (compare !== undefined && next === compare) {
      drafts.delete(key);
    } else {
      drafts.set(key, next);
    }
  };

  const load = async (replaceDraft: boolean) => {
    setLoading(true);
    setLoadError("");
    try {
      const view = await bridge.OwnerInstructions(store.profileId);
      if (!alive.current) return;
      setSaved(view);
      setLatest(view);
      setConflict(false);
      setSaveError("");
      if (replaceDraft || !drafts.has(key)) {
        drafts.delete(key);
        setDraftState(view.text);
      } else {
        const kept = drafts.get(key)!;
        setDraftState(kept);
        if (kept === view.text) drafts.delete(key);
      }
    } catch (err) {
      if (!alive.current || isStale(err)) return;
      setLoadError(errorMessage(err, "Could not load instructions."));
    } finally {
      if (alive.current) setLoading(false);
    }
  };

  useEffect(() => {
    alive.current = true;
    void load(false);
    return () => {
      alive.current = false;
    };
  }, [key]);

  const maxChars = saved?.max_chars || DEFAULT_MAX_CHARS;
  const count = runeCount(draft);
  const tooLong = count > maxChars;
  const dirty = saved !== null && draft !== saved.text;
  const block = mutationBlock.value;
  const canSave = saved !== null && dirty && !tooLong && !saving && !block && !conflict;

  const onInput = (value: string) => {
    setDraft(value);
    setStatus("");
    setSaveError("");
  };

  const save = async () => {
    if (!saved || !canSave) return;
    setSaving(true);
    setStatus("Saving…");
    setSaveError("");
    setConflict(false);
    try {
      const next = await bridge.SaveOwnerInstructions(store.profileId, {
        text: draft,
        revision: saved.revision,
      });
      if (!alive.current) return;
      setSaved(next);
      setLatest(next);
      drafts.delete(key);
      setDraftState(next.text);
      setStatus("Saved. Applies from the next run.");
      announce("Instructions saved");
    } catch (err) {
      if (!alive.current || isStale(err)) return;
      setStatus("");
      const apiErr = err as ApiError | undefined;
      if (apiErr?.code === "conflict") {
        setConflict(true);
        setSaveError("Instructions changed elsewhere. Your draft is kept; review or rebase before saving.");
        try {
          const fresh = await bridge.OwnerInstructions(store.profileId);
          if (alive.current) setLatest(fresh);
        } catch {
          // Keep conflict banner; user can still reload.
        }
      } else {
        setSaveError(errorMessage(err, "Could not save instructions."));
      }
    } finally {
      if (alive.current) setSaving(false);
    }
  };

  const loadLatest = async () => {
    setStatus("");
    setSaveError("");
    setConflict(false);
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
    setStatus("Draft kept on the newest revision. Click Save to apply it.");
    if (draft === latest.text) {
      drafts.delete(key);
    } else {
      drafts.set(key, draft);
    }
  };

  return (
    <section class="as-sec" aria-label="Instructions">
      <header class="as-sec-h">
        <h3 class="t1">Instructions</h3>
      </header>
      <p class="as-note inst-sub">
        Read on every run — root conversations, subagents (even with memory &ldquo;none&rdquo;), roles, and the Resident.
      </p>
      {loading && saved === null ? (
        <p class="as-note" role="status">Loading instructions…</p>
      ) : loadError && saved === null ? (
        <div class="inst-alert" role="alert">
          <p class="as-note err">Could not load instructions: {loadError}</p>
          <div class="inst-alert-acts">
            <Button size="sm" onClick={() => void load(false)}>Retry</Button>
          </div>
        </div>
      ) : (
        <div class="inst-card">
          <div class="inst-head">
            <label class="inst-label" for="owner-instructions-text">Text</label>
            <span class={`inst-count mono${tooLong ? " over" : ""}`} aria-live="polite">
              {formatCount(count)} / {formatCount(maxChars)}
            </span>
          </div>
          <textarea
            id="owner-instructions-text"
            class="field inst-text"
            rows={10}
            value={draft}
            disabled={saving}
            placeholder="Write rules for this agent — tone, format, what to ask before doing…"
            onInput={(e) => onInput(e.currentTarget.value)}
          />
          {tooLong && (
            <p class="as-note err" role="alert">
              Instructions must be at most {formatCount(maxChars)} characters.
            </p>
          )}
          {conflict && (
            <div class="inst-alert" role="alert">
              <p class="as-note err">{saveError}</p>
              <div class="inst-alert-acts">
                <Button size="sm" variant="primary" onClick={keepMyDraft}>Keep my draft</Button>
                <Button size="sm" onClick={() => void loadLatest()}>Load latest</Button>
              </div>
            </div>
          )}
          {!conflict && saveError && (
            <p class="as-note err" role="alert">{saveError}</p>
          )}
          <div class="inst-foot">
            <p class="as-note inst-hint">
              Applies from the next run. The agent has no command to change this text; what it learns itself stays in Memory.
            </p>
            <Button variant="primary" disabled={!canSave} tip={block || undefined} onClick={() => void save()}>
              {saving ? "Saving…" : "Save"}
            </Button>
          </div>
          {status && (
            <p class="as-note" role="status">{status}</p>
          )}
        </div>
      )}
    </section>
  );
}
