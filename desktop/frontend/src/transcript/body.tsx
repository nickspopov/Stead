// Message bodies (spec §5.1, §5.6): markdown or plain text, the captured
// preview notice with Load full, and attachments.

import { useLayoutEffect, useMemo, useRef } from "preact/hooks";
import { OpenURL } from "../bridge/wails";
import { openTarget, renderMarkdown } from "../markdown/render";
import { announce } from "../shell/state";
import type { TranscriptRow } from "./completeness";
import { fullTime, hhmm } from "./markers";
import { Attachments, copy, PreviewNotice, useFull, type Attachment } from "./step";

export type Row = TranscriptRow & { attachments?: Attachment[] };

export interface RowContext {
  profileId: string;
  conversationId: string;
  agentName: string;
  /** Agent prose offers Reply (a writable ordinary root whose daemon has input.reply_to). */
  replies?: boolean;
  /** Called after a truncated message body finishes rendering its full text. */
  onFull?: () => void;
}

/** Markdown is the single innerHTML sink of a message. Links open only through OpenURL. */
export function Markdown({ text, breaks = false }: { text: string; breaks?: boolean }) {
  const rendered = useMemo(() => renderMarkdown(text, breaks), [text, breaks]);
  const onClick = (e: MouseEvent) => {
    const target = e.target as Element;
    const anchor = target.closest("a");
    if (anchor) {
      e.preventDefault();
      const url = openTarget(anchor);
      if (url) {
        void OpenURL(url).catch((err: { message?: string }) => announce(err.message ?? "The link could not be opened."));
      }
      return;
    }
    const button = target.closest("button.code-btn") as HTMLElement | null;
    if (button?.dataset.action === "copy") {
      copy(rendered.codes[Number(button.dataset.code)]);
    } else if (button?.dataset.action === "wrap") {
      button.closest(".code-block")?.classList.toggle("wrap");
    }
  };
  return <div class="md" onClick={onClick} dangerouslySetInnerHTML={{ __html: rendered.html }} />;
}

/**
 * Body is a message text: the captured preview, or the full text once loaded through the content route.
 * notice drops the host preamble of a host notice (noticeText); the card around it already says who and what.
 */
export function Body({ row, ctx, markdown, notice = false }: { row: Row; ctx: RowContext; markdown: boolean; notice?: boolean }) {
  const text = row.text ?? { text: "", bytes: 0 };
  const f = useFull(text, { profileId: ctx.profileId, conversationId: ctx.conversationId, messageId: row.id, field: "text" });
  const wasTruncated = useRef(f.truncated);
  useLayoutEffect(() => {
    if (wasTruncated.current && !f.truncated) {
      ctx.onFull?.();
    }
    wasTruncated.current = f.truncated;
  }, [f.truncated]);
  const shown = notice ? noticeText(f.shown) : f.shown;
  return (
    <>
      {shown && (markdown ? <Markdown text={shown} breaks={row.source?.kind === "owner" || row.source?.kind === "import"} /> : <div class="plain">{shown}</div>)}
      {f.truncated && <PreviewNotice text={text} onLoad={() => void f.load()} busy={f.busy} error={f.error} />}
      <Attachments items={row.attachments} profileId={ctx.profileId} conversationId={ctx.conversationId} messageId={row.id} />
    </>
  );
}

/** Time is a caption HH:MM; copying it copies the ISO time. */
export function Time({ iso, prefix }: { iso?: string; prefix?: string }) {
  if (!iso) {
    return null;
  }
  return (
    <time class="time num" dateTime={iso} title={fullTime(iso)} onCopy={(e) => (e.clipboardData?.setData("text/plain", iso), e.preventDefault())}>
      {prefix}
      {hhmm(iso)}
    </time>
  );
}

/** firstLine is the first non-empty line of a text, for one-line row labels. */
export function firstLine(text: string): string {
  return text.split("\n").find((l) => l.trim() !== "")?.trim() ?? "";
}

/**
 * hostEnvelope is a host notice's leading "[label …]" line and the "reply: …" / "note: …" lines the host
 * writes directly under it (internal/engine/event_notes.go); history from before those lines has none.
 */
const hostEnvelope = /^\[[^\]\n]*\][ \t]*(?:\n(?:reply|note): [^\n]*)*(?:\n|$)/;

/**
 * noticeText strips the host preamble of a host notice: the envelope and, for subagent notices
 * (internal/tasks/runtime.go), the line 'Subagent "NAME" (ID) STATUS.' or '… update: STATUS.' and a "Result:" line.
 */
export function noticeText(text: string): string {
  return text
    .replace(hostEnvelope, "")
    .replace(/^\s*Subagent "(?:[^"\\\n]|\\.)*" \([^)\n]*\) (?:update: )?[^\n]*\.(?:\n|$)(?:Result:[ \t]*(?:\n|$))?/, "")
    .trim();
}

/** bashDone summarises a [bash-done] host message: command · exit N. */
export function bashDone(text: string): string {
  try {
    const body = JSON.parse(text.replace(hostEnvelope, "")) as { command?: string; exit_code?: number | null };
    return [body.command, body.exit_code !== undefined && body.exit_code !== null ? `exit ${body.exit_code}` : ""].filter(Boolean).join(" · ");
  } catch {
    return "";
  }
}
