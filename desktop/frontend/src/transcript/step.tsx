// Step card (spec §3.1 "Step card"): one python_repl call/result pair. The
// collapsed row is the summary line; the card shows code and every result
// field, keeps stdout and stderr apart, and pages a truncated field through
// the content route. Copy always copies the original text, never DOM text.

import type { ComponentChildren, ComponentType } from "preact";
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { generation } from "../bridge/events";
import type { BoundedText, Reply, Step } from "../bridge/types";
import { staleGeneration, toError } from "../bridge/wails";
import { highlight } from "../markdown/render";
import { openPanel } from "../panel/state";
import { prefs } from "../state/prefs";
import { Icon, Spinner, formatDuration } from "../ui";
import { stepLabel } from "./labels";
import type { Preview } from "./previews";

/** Attachment descriptor of API-5 on Row.attachments and Step.attachments. */
export interface Attachment {
  index: number;
  /** image: stored inline with the message; file: sent to the model by path. */
  kind: "image" | "file";
  mime: string;
  bytes: number;
  /** name is the original file name an owner row recorded. */
  name?: string;
}

export interface AttachmentProps {
  profileId: string;
  conversationId: string;
  /** Message that carries the image: Row.id for a user row, result_message_id for a step. */
  messageId: number;
  attachment: Attachment;
  /** Fallback label "Image N"; original names are never invented. */
  label: string;
}

/** Artifact descriptor of API-7 on Step.artifacts. */
export interface Artifact {
  id: number;
  name: string;
  mime: string;
  bytes: number;
  caption?: string;
  created_at: string;
  evicted?: boolean;
}

export interface ArtifactsProps {
  profileId: string;
  artifacts: Artifact[];
}

/**
 * FE-7 sets media.Attachment to mount thumbnails; until then a placeholder
 * holds the slot. media.Artifacts renders the artifact cards after a step,
 * outside the collapsed card.
 */
export const media: { Attachment?: ComponentType<AttachmentProps>; Artifacts?: ComponentType<ArtifactsProps> } = {};

function AttachmentSlot(props: AttachmentProps) {
  const Mounted = media.Attachment;
  if (Mounted) {
    return <Mounted {...props} />;
  }
  return (
    <span class="attachment-slot" data-message={props.messageId} data-index={props.attachment.index} title={`${props.attachment.mime} · ${size(props.attachment.bytes)}`}>
      {props.label}
    </span>
  );
}

export function Attachments({ items, profileId, conversationId, messageId }: { items?: Attachment[]; profileId: string; conversationId: string; messageId?: number }) {
  if (!items?.length || !messageId) {
    return null;
  }
  return (
    <div class="attachments">
      {items.map((a) => (
        <AttachmentSlot key={a.index} profileId={profileId} conversationId={conversationId} messageId={messageId} attachment={a} label={a.kind === "file" ? `File ${a.index + 1}` : `Image ${a.index + 1}`} />
      ))}
    </div>
  );
}

export interface ContentPage {
  field: string;
  offset: number;
  text: string;
  bytes: number;
  next_offset?: number;
}

/** Content reads one page of a field (API-6), with the stale Reply check of bridge/wails.ts. */
export async function Content(p: string, conversationID: string, messageID: number, field: string, offset: number, limit: number): Promise<ContentPage> {
  let reply: Reply<ContentPage>;
  try {
    reply = (await window.go.main.App.Content(p, conversationID, messageID, field, offset, limit)) as Reply<ContentPage>;
  } catch (err) {
    throw toError(err);
  }
  if (reply.generation !== generation.value || (reply.profile_id ?? "") !== p) {
    throw { code: staleGeneration, message: "reply from another connection or profile", retryable: false };
  }
  return reply.data;
}

/** fullContent pages a field from offset 0 until next_offset is absent and joins the pages. */
export async function fullContent(p: string, conversationID: string, messageID: number, field: string): Promise<string> {
  let text = "";
  for (let offset: number | undefined = 0; offset !== undefined; ) {
    const page: ContentPage = await Content(p, conversationID, messageID, field, offset, 0);
    text += page.text;
    offset = page.next_offset;
  }
  return text;
}

export function size(bytes: number): string {
  if (bytes < 1024) {
    return `${bytes} B`;
  }
  const kb = bytes / 1024;
  if (kb < 1024) {
    return `${kb < 10 ? kb.toFixed(1) : Math.round(kb)} KB`;
  }
  return `${(kb / 1024).toFixed(1)} MB`;
}

export function copy(text: string): void {
  void navigator.clipboard?.writeText(text);
}

/** Where a bounded field lives, for Load full and Copy full. */
export interface FieldRef {
  profileId: string;
  conversationId: string;
  messageId: number;
  field: string;
}

/**
 * useFull holds the full value of a truncated field once loaded. load() pages
 * the content route; the captured preview stays shown until it succeeds.
 */
export function useFull(text: BoundedText, ref: FieldRef) {
  const [full, setFull] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const load = async (): Promise<string | null> => {
    if (full !== null) {
      return full;
    }
    setBusy(true);
    try {
      const value = await fullContent(ref.profileId, ref.conversationId, ref.messageId, ref.field);
      setFull(value);
      setError("");
      return value;
    } catch (err) {
      setError((err as { message?: string }).message ?? String(err));
      return null;
    } finally {
      setBusy(false);
    }
  };
  return { shown: full ?? text.text, truncated: !!text.truncated && full === null, load, error, busy };
}

const encoder = new TextEncoder();

export function PreviewNotice({ text, onLoad, busy, error }: { text: BoundedText; onLoad: () => void; busy: boolean; error: string }) {
  return (
    <div class="preview-notice">
      <Icon name="alert" size={14} />
      <span class="t1">
        Captured preview: {size(encoder.encode(text.text).length)} of {size(text.bytes)}
      </span>
      <button type="button" class="btn ghost sm" disabled={busy} onClick={onLoad}>
        Load full
      </button>
      {error && <span class="t1 error">{error}</span>}
    </div>
  );
}

const visibleLines = 12;
const lineCount = (s: string) => (s === "" ? 0 : s.replace(/\n$/, "").split("\n").length);
const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

/** Well is one labelled block of a step card: label, line count, Copy, and a 12-line clamp. */
function Well({ label, field, lines, onCopy, extra, children }: { label: string; field: string; lines: number; onCopy: () => void; extra?: ComponentChildren; children: ComponentChildren }) {
  return (
    <div class={`well field-${field}`}>
      <div class="well-head">
        <span class="well-label">{label}</span>
        <span class="num">{plural(lines, "line")}</span>
        {extra}
        <button type="button" class="well-btn" data-action="copy" onClick={onCopy}>
          Copy
        </button>
      </div>
      {children}
    </div>
  );
}

/** Output is one result field: mono, 12 lines visible, Show all, Copy of the original text. */
function Output({ label, text, fieldRef }: { label: string; text: BoundedText; fieldRef: FieldRef }) {
  const f = useFull(text, fieldRef);
  const [all, setAll] = useState(false);
  const lines = f.shown.split("\n");
  const long = lines.length > visibleLines;
  return (
    <Well label={label} field={label} lines={lineCount(f.shown)} onCopy={() => copy(f.shown)}>
      <pre class="mono">{long && !all ? lines.slice(0, visibleLines).join("\n") : f.shown}</pre>
      {long && (
        <button type="button" class="well-more" onClick={() => setAll(!all)}>
          {all ? "Show less" : `Show all ${lines.length} lines`}
        </button>
      )}
      {f.truncated && <PreviewNotice text={text} onLoad={() => void f.load()} busy={f.busy} error={f.error} />}
    </Well>
  );
}

function Code({ code, fieldRef }: { code: BoundedText; fieldRef: FieldRef }) {
  const f = useFull(code, fieldRef);
  const [all, setAll] = useState(false);
  const lines = f.shown.split("\n");
  const long = lines.length > visibleLines;
  const copyFull = async () => {
    const value = await f.load();
    if (value !== null) {
      copy(value);
    }
  };
  const extra = code.truncated && (
    <button type="button" class="well-btn" data-action="copy-full" onClick={() => void copyFull()}>
      Copy full
    </button>
  );
  return (
    <Well label="code" field="code" lines={lineCount(f.shown)} onCopy={() => copy(f.shown)} extra={extra}>
      <pre class="mono">
        <code class="hljs" dangerouslySetInnerHTML={{ __html: highlight(long && !all ? lines.slice(0, visibleLines).join("\n") : f.shown, "python") }} />
      </pre>
      {long && (
        <button type="button" class="well-more" onClick={() => setAll(!all)}>
          {all ? "Show less" : `Show all ${lines.length} lines`}
        </button>
      )}
      {f.truncated && <PreviewNotice text={code} onLoad={() => void f.load()} busy={f.busy} error={f.error} />}
    </Well>
  );
}

const statusText: Record<string, string> = {
  ok: "Succeeded",
  error: "Failed",
  interrupted: "Effects unknown",
  cancelled: "Cancelled",
  running: "Running",
};

/** StatusIcon is the 16 px lead of a step row. */
export function StatusIcon({ status }: { status: string }) {
  const lead =
    status === "ok" ? <Icon name="check" size={14} /> : status === "error" ? <Icon name="x" size={14} /> : status === "interrupted" ? <Icon name="alert" size={14} /> : status === "cancelled" ? <Icon name="stop" size={14} /> : <Spinner />;
  return (
    <span class={`lead st-${status}`} role="img" aria-label={statusText[status] ?? statusText.running}>
      {lead}
    </span>
  );
}

export interface StepProps {
  /** The step row id, which is the call message id. */
  callId: number;
  step: Step & { attachments?: Attachment[]; artifacts?: Artifact[] };
  profileId: string;
  conversationId: string;
  /** tool.finished duration when the committed step has none. */
  previewDuration?: number;
  /** Initial state of the card; default from the executionDetails preference. */
  open?: boolean;
}

/**
 * StepRow is one 24 px ledger row (status · verb · object · duration). A click
 * opens the step card in place; ⌘-click or ⌥Enter opens it in the side panel.
 */
export function StepRow({ callId, step, profileId, conversationId, previewDuration, open: initial }: StepProps) {
  const [open, setOpen] = useState(initial ?? prefs.value.executionDetails === "expanded");
  // Opening moves the summary into the card (a new node); keep keyboard focus on it.
  const button = useRef<HTMLButtonElement>(null);
  const refocus = useRef(false);
  useLayoutEffect(() => {
    if (refocus.current) {
      refocus.current = false;
      button.current?.focus();
    }
  }, [open]);
  const toggle = (e: MouseEvent) => {
    refocus.current = document.activeElement === e.currentTarget;
    setOpen(!open);
  };
  const label = stepLabel(step.code.text);
  const ms = step.duration_ms ?? previewDuration;
  const result = step.result_message_id;
  const ref = (messageId: number, field: string): FieldRef => ({ profileId, conversationId, messageId, field });
  const Artifacts = media.Artifacts;
  const toPanel = () => openPanel({ kind: "step", conversationId, messageId: callId });
  const summary = (
    <button
      ref={button}
      type="button"
      class={`step step-summary st-${step.status}`}
      aria-expanded={open}
      data-call={step.call_id}
      onClick={(e) => (e.metaKey ? toPanel() : toggle(e))}
      onKeyDown={(e) => e.key === "Enter" && e.altKey && (e.preventDefault(), toPanel())}
    >
      <StatusIcon status={step.status} />
      <span class="verb t1">{label.verb}</span>
      <span class="obj mono t1">{label.object}</span>
      <span class="dur num">{ms !== undefined ? formatDuration(ms) : ""}</span>
    </button>
  );
  return (
    <>
      {open ? (
        <div class="card">
          {summary}
          <Code code={step.code} fieldRef={ref(callId, "code")} />
          {result !== undefined &&
            (["stdout", "stderr", "value", "error"] as const).map((field) => {
              const text = step[field];
              return text && text.bytes > 0 ? <Output key={field} label={field} text={text} fieldRef={ref(result, field)} /> : null;
            })}
          <Attachments items={step.attachments} profileId={profileId} conversationId={conversationId} messageId={result} />
          {step.status === "interrupted" && <p class="card-note">Effects unknown: the call was interrupted before a durable result.</p>}
        </div>
      ) : (
        summary
      )}
      {Artifacts && !!step.artifacts?.length && <Artifacts profileId={profileId} artifacts={step.artifacts} />}
    </>
  );
}

/** PreviewStep is a live tool call with no committed row yet. */
export function PreviewStep({ preview }: { preview: Preview }) {
  return (
    <div class={`step st-${preview.status}`} data-call={preview.call_id}>
      <StatusIcon status={preview.status} />
      <span class="verb t1">{preview.tool_name === "python_repl" ? "python" : preview.tool_name}</span>
      <span class="obj t1">Not committed yet</span>
      <span class="dur num">{preview.duration_ms !== undefined ? formatDuration(preview.duration_ms) : ""}</span>
    </div>
  );
}
