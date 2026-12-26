import { effect } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import type { ApiError } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { isStale } from "../bridge/wails";
import type { SectionProps } from "../shell/slots";
import { announce, mutationBlock } from "../shell/state";
import { connection } from "../state/profile";
import { Button } from "../ui/Button";
import "./instructions.css";

export const INSTRUCTIONS_LIMIT = 8000;

type ServerState = { kind: "unknown" } | { kind: "damaged" } | { kind: "text"; text: string };
interface Draft {
  readonly text: string;
  readonly base: string | null;
}

const drafts = new Map<string, Draft>();

// Matches Go's unicode.IsSpace (used by strings.TrimSpace): includes U+0085, excludes U+FEFF.
const GO_SPACE = /^[\t\n\v\f\r \u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000]*$/;

const runeCount = (s: string) => Array.from(s).length;
const formatCount = (n: number) => n.toLocaleString("en-US");
const normalize = (s: string) => (GO_SPACE.test(s) ? "" : s);
const isDamaged = (err: ApiError | undefined) => err?.details?.reason === "damaged";
const isUnknown = (err: ApiError | undefined) =>
  !!(err && (err.retryable || err.code === "unavailable" || err.code === "unknown"));

export function clearInstructionDrafts() {
  drafts.clear();
}

export function InstructionsView({ store }: SectionProps) {
  const key = `${store.generation}:${store.profileId}`;
  const [server, setServer] = useState<ServerState>({ kind: "unknown" });
  const [draft, setDraftState] = useState<Draft | null>(() => drafts.get(key) ?? null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<{ text: string; err?: boolean } | null>(null);
  const alive = useRef(true);
  const seq = useRef(0);
  const saveSeq = useRef(0);
  const savingRef = useRef(false);
  const deferredRefresh = useRef(false);
  const serverRef = useRef<ServerState>({ kind: "unknown" });

  const updateServer = (next: ServerState) => {
    serverRef.current = next;
    setServer(next);
  };

  const setDraft = (next: Draft | null) => {
    setDraftState(next);
    if (next === null) drafts.delete(key);
    else drafts.set(key, next);
  };

  const clearIfSameDraft = (target: Draft | null): boolean => {
    if (target !== null && drafts.get(key) === target) {
      drafts.delete(key);
      setDraftState(null);
      return true;
    }
    return false;
  };

  interface RefreshOpts {
    confirmDraft?: Draft | null;
    lostSave?: boolean;
    background?: boolean;
  }

  const refresh = async (opts: RefreshOpts = {}) => {
    const { confirmDraft = null, lostSave = false, background = false } = opts;
    if (background && savingRef.current) {
      deferredRefresh.current = true;
      return;
    }
    const id = ++seq.current;
    if (!background) setLoading(true);
    try {
      const view = await bridge.OwnerInstructions(store.profileId);
      if (!alive.current || id !== seq.current) return;
      const prevServer = serverRef.current;
      const valueChanged = prevServer.kind !== "text" || prevServer.text !== view.text;
      const confirmed = confirmDraft !== null && view.text === normalize(confirmDraft.text);
      let clearedDraft = confirmed ? clearIfSameDraft(confirmDraft) : false;
      updateServer({ kind: "text", text: view.text });
      const cur = drafts.get(key) ?? null;
      if (cur !== null && normalize(cur.text) === view.text) {
        if (clearIfSameDraft(cur)) clearedDraft = true;
      }
      const remaining = drafts.get(key) ?? null;
      const hasConflict = remaining !== null && remaining.base !== view.text && normalize(remaining.text) !== view.text;
      if (confirmed) {
        setNotice({ text: "Saved." });
      } else if (lostSave && !hasConflict) {
        setNotice({ text: "Stead has not confirmed the save. Your draft is kept." });
      } else if (!background || valueChanged || clearedDraft) {
        setNotice(null);
      }
    } catch (err) {
      if (!alive.current || id !== seq.current || isStale(err)) return;
      const apiErr = err as ApiError | undefined;
      if (isDamaged(apiErr)) {
        updateServer({ kind: "damaged" });
        setNotice(null);
      } else if (background && serverRef.current.kind === "text") {
        // Keep the last known good view on a background refresh blip.
        return;
      } else {
        updateServer({ kind: "unknown" });
        setNotice({
          text: lostSave ? "Stead has not confirmed the save. Your draft is kept." : "Could not load instructions.",
          err: !lostSave,
        });
      }
    } finally {
      if (alive.current && id === seq.current) setLoading(false);
    }
  };

  useEffect(() => {
    alive.current = true;
    void refresh();
    let prev = connection.value;
    const stopConn = effect(() => {
      const next = connection.value;
      if (next === "connected" && prev !== "connected" && alive.current) {
        void refresh({ background: true });
      }
      prev = next;
    });
    const onVisible = () => {
      if (!document.hidden && alive.current) void refresh({ background: true });
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      alive.current = false;
      ++seq.current;
      ++saveSeq.current;
      stopConn();
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [key]);

  const shown = draft ? draft.text : server.kind === "text" ? server.text : "";
  const count = runeCount(shown);
  const tooLong = count > INSTRUCTIONS_LIMIT;
  const conflict = server.kind === "text" && draft !== null && draft.base !== server.text && normalize(draft.text) !== server.text;
  const dirty = server.kind === "damaged" || (server.kind === "text" && draft !== null && normalize(draft.text) !== server.text);
  const block = mutationBlock.value;
  const canSave = server.kind !== "unknown" && dirty && !tooLong && !saving && !block && !conflict;

  const onInput = (value: string) => {
    setNotice(null);
    if (server.kind === "text" && normalize(value) === server.text) {
      setDraft(null);
      return;
    }
    const base = draft ? draft.base : server.kind === "text" ? server.text : null;
    setDraft({ text: value, base });
  };

  const save = async () => {
    if (!canSave) return;
    const sentDraft = drafts.get(key) ?? null;
    const sentText = shown;
    const base = server.kind === "damaged" ? null : server.text;
    const sid = ++saveSeq.current;
    savingRef.current = true;
    deferredRefresh.current = false;
    // Invalidate any pre-write reads in flight.
    ++seq.current;
    setSaving(true);
    setNotice({ text: "Saving…" });
    try {
      const next = await bridge.SaveOwnerInstructions(store.profileId, { text: sentText, base });
      if (!alive.current || sid !== saveSeq.current) return;
      clearIfSameDraft(sentDraft);
      updateServer({ kind: "text", text: next.text });
      setNotice({ text: "Saved." });
      announce("Instructions saved");
    } catch (err) {
      if (!alive.current || sid !== saveSeq.current || isStale(err)) return;
      const apiErr = err as ApiError | undefined;
      if (isUnknown(apiErr)) {
        updateServer({ kind: "unknown" });
        setNotice({ text: "Stead has not confirmed the save. Your draft is kept." });
        deferredRefresh.current = false;
        await refresh({ confirmDraft: sentDraft, lostSave: true });
      } else if (apiErr?.code === "conflict" || isDamaged(apiErr)) {
        updateServer({ kind: "unknown" });
        setNotice(null);
        deferredRefresh.current = false;
        await refresh({ confirmDraft: apiErr?.code === "conflict" ? sentDraft : null });
      } else {
        setNotice({ text: "Could not save instructions.", err: true });
      }
    } finally {
      if (sid === saveSeq.current) {
        savingRef.current = false;
        if (alive.current) {
          setSaving(false);
          if (deferredRefresh.current) {
            deferredRefresh.current = false;
            void refresh({ background: true });
          }
        }
      }
    }
  };

  const keepMyDraft = () => {
    if (server.kind !== "text") return;
    setDraft({ text: shown, base: server.text });
    setNotice({ text: "Press Save to replace the saved text with your draft." });
  };

  const loadSaved = () => {
    if (server.kind !== "text") return;
    setDraft(null);
    setNotice(null);
  };

  return (
    <section class="as-sec" aria-label="Instructions">
      <header class="as-sec-h">
        <h3 class="t1">Instructions</h3>
      </header>
      <p id="owner-instructions-desc" class="as-note">
        Your own part of the system prompt. Every conversation of this agent reads it, and so does every subagent it starts, even one without memory.
      </p>
      {server.kind === "unknown" && loading && draft === null ? (
        <p class="as-note" role="status">Loading instructions…</p>
      ) : server.kind === "unknown" && draft === null ? (
        <div class="inst-conflict">
          <p class="as-note err" role="alert">{notice?.text || "Could not load instructions."}</p>
          <div class="inst-conflict-acts">
            <Button size="sm" onClick={() => void refresh()}>Retry</Button>
          </div>
        </div>
      ) : (
        <>
          {server.kind === "damaged" && (
            <div class="inst-conflict">
              <p class="as-note err" role="alert">
                The stored instructions record is damaged; the old text cannot be shown. Every run of this agent fails until you replace it below.
              </p>
            </div>
          )}
          <textarea
            id="owner-instructions-text"
            class="field inst-text"
            aria-label="Instructions"
            aria-describedby="owner-instructions-desc"
            rows={9}
            value={shown}
            readOnly={saving}
            onInput={(e) => onInput(e.currentTarget.value)}
          />
          <p class={`as-note${tooLong ? " err" : ""}`}>
            {formatCount(count)} of {formatCount(INSTRUCTIONS_LIMIT)} characters
          </p>
          {tooLong && (
            <p class="as-note err" role="alert">
              Instructions must be at most {formatCount(INSTRUCTIONS_LIMIT)} characters.
            </p>
          )}
          {server.kind === "unknown" && !loading && (
            <div class="inst-conflict">
              <p class="as-note err" role="alert">{notice?.text || "Could not load instructions."}</p>
              <div class="inst-conflict-acts">
                <Button size="sm" onClick={() => void refresh()}>Retry</Button>
              </div>
            </div>
          )}
          {conflict && (
            <div class="inst-conflict">
              <p class="as-note err" role="alert">This text was changed in another window. Your draft is kept.</p>
              <p class="as-note">Saved text:</p>
              <pre class="inst-saved" tabIndex={0} aria-label="Saved text">{server.text || "(empty)"}</pre>
              <div class="inst-conflict-acts">
                <Button size="sm" variant="primary" onClick={keepMyDraft}>Keep my draft</Button>
                <Button size="sm" onClick={loadSaved}>Load the saved text</Button>
              </div>
            </div>
          )}
          <div class="inst-actions">
            <Button variant="primary" disabled={!canSave} tip={block || undefined} onClick={() => void save()}>
              {saving ? "Saving…" : server.kind === "damaged" ? "Replace the damaged text" : "Save"}
            </Button>
          </div>
          <p class="as-note">
            Applies from the next run. The agent has no command to change this text; what it learns itself stays in Memory.
          </p>
          {notice && server.kind !== "unknown" && (
            <p class={notice.err ? "as-note err" : "as-note"} role={notice.err ? "alert" : "status"}>
              {notice.text}
            </p>
          )}
        </>
      )}
    </section>
  );
}
