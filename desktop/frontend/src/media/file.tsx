// Owner files other than inline images: the same tile in the composer
// tray and in a sent message. A video shows its first frame and plays in the
// lightbox; a PDF opens in the system viewer; text and code open a read-only
// viewer of the first 200 KB; anything else is a card with Open and Reveal in
// Finder. Inline images keep their thumbnails (thumbnail.tsx, attachments.tsx).

import { signal } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import { escapeHTML, highlight } from "../markdown/render";
import { size } from "../transcript/step";
import { IconButton, Tooltip } from "../ui";
import { Icon } from "../ui/icons";
import { OpenFile, RevealFile } from "./bridge";
import { openLightbox, type LightboxItem } from "./lightbox";

export interface FileInfo {
  profileId: string;
  conversationId: string;
  name: string;
  mime: string;
  bytes: number;
  /** ref names the attachment for Open and Reveal: a staged id, or a sent message and index. */
  ref: FileRef;
  src: string;
}

export type FileRef = { stagedId: string } | { messageId: number; index: number };

const refArgs = (ref: FileRef): [string, number, number] => ("stagedId" in ref ? [ref.stagedId, 0, 0] : ["", ref.messageId, ref.index]);

export type FileKind = "image" | "video" | "pdf" | "text" | "other";

const inlineImages = ["image/png", "image/jpeg", "image/gif", "image/webp"];
const textMimes = ["application/json", "application/xml", "application/javascript", "application/x-sh", "application/x-yaml", "application/toml", "image/svg+xml"];
/** languages maps extensions to the highlight.js languages markdown registers. */
const languages: Record<string, string> = {
  ts: "typescript", tsx: "typescript", mts: "typescript", js: "javascript", jsx: "javascript", mjs: "javascript", cjs: "javascript",
  py: "python", go: "go", sh: "bash", bash: "bash", zsh: "bash", json: "json", yaml: "yaml", yml: "yaml", md: "markdown",
  sql: "sql", css: "css", scss: "css", html: "xml", xml: "xml", svg: "xml", diff: "diff", patch: "diff",
};
const textExtensions = new Set([
  ...Object.keys(languages),
  "txt", "log", "csv", "tsv", "toml", "ini", "conf", "env", "rs", "rb", "java", "kt", "swift", "c", "h", "cc", "cpp", "hpp", "cs",
  "lua", "php", "pl", "r", "mod", "sum", "lock", "gitignore", "dockerfile", "makefile", "proto", "graphql", "vue", "svelte",
]);

export function extension(name: string): string {
  const base = name.toLowerCase();
  const dot = base.lastIndexOf(".");
  return dot > 0 ? base.slice(dot + 1) : base === "dockerfile" || base === "makefile" ? base : "";
}

export function fileKind(name: string, rawMime: string): FileKind {
  const mime = rawMime.split(";")[0].trim().toLowerCase();
  if (inlineImages.includes(mime)) {
    return "image";
  }
  if (mime.startsWith("video/")) {
    return "video";
  }
  if (mime === "application/pdf") {
    return "pdf";
  }
  if (mime.startsWith("text/") || textMimes.includes(mime) || textExtensions.has(extension(name))) {
    return "text";
  }
  return "other";
}

/** viewerMax is how much of a text file the viewer reads. */
export const viewerMax = 200 << 10;

interface Viewer {
  file: FileInfo;
  text?: string;
  error?: string;
  opener: HTMLElement | null;
}

export const viewer = signal<Viewer | null>(null);

export async function openViewer(file: FileInfo, opener: HTMLElement | null): Promise<void> {
  viewer.value = { file, opener };
  try {
    const response = await fetch(file.src, { headers: { Range: `bytes=0-${viewerMax - 1}` } });
    if (!response.ok) {
      throw new Error(response.status === 404 ? "File unavailable" : `HTTP ${response.status}`);
    }
    const text = new TextDecoder().decode(await response.arrayBuffer());
    if (viewer.value?.file === file) {
      viewer.value = { file, text, opener };
    }
  } catch (err) {
    if (viewer.value?.file === file) {
      viewer.value = { file, error: (err as Error).message, opener };
    }
  }
}

function closeViewer() {
  const opener = viewer.value?.opener;
  viewer.value = null;
  opener?.focus();
}

/** TextViewer: the read-only viewer of one text file, mounted with the lightbox. */
export function TextViewer() {
  const open = viewer.value;
  const dialog = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (open) {
      dialog.current?.focus();
    }
  }, [!!open]);
  if (!open) {
    return null;
  }
  const { file, text, error } = open;
  const lang = languages[extension(file.name)] ?? "";
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closeViewer();
    }
  };
  return (
    <div class="lightbox file-viewer" role="dialog" aria-modal="true" aria-label={file.name} tabIndex={-1} ref={dialog} onKeyDown={onKey}>
      <div class="lightbox-bar">
        <span class="lightbox-meta">
          {file.name} · {size(file.bytes)}
          {file.bytes > viewerMax ? ` · first ${size(viewerMax)} shown` : ""}
        </span>
        <IconButton icon="external" label="Open in default app" onClick={() => void OpenFile(file.profileId, file.conversationId, ...refArgs(file.ref)).catch(() => undefined)} />
        <IconButton icon="x" label="Close" shortcut="Esc" onClick={closeViewer} />
      </div>
      <div class="file-viewer-body">
        {error && <p class="media-missing">{error}</p>}
        {!error && text === undefined && <p class="file-viewer-loading">Loading…</p>}
        {text !== undefined && (
          <pre class="file-viewer-code">
            <code class={lang ? `hljs language-${lang}` : undefined} dangerouslySetInnerHTML={{ __html: lang ? highlight(text, lang) : escapeHTML(text) }} />
          </pre>
        )}
      </div>
    </div>
  );
}

const kindIcon = { video: "film", pdf: "fileText", text: "fileText", other: "file", image: "file" } as const;

/**
 * FileTile renders one non-image file. Open and Reveal act on the staged
 * path through Go; their failure is shown under the card.
 */
export function FileTile({ file }: { file: FileInfo }) {
  // An image that reaches a tile is not inline (too large or undecodable): it is never loaded, only opened.
  const sorted = fileKind(file.name, file.mime);
  const kind = sorted === "image" ? "other" : sorted;
  const [posterFailed, setPosterFailed] = useState(false);
  const [error, setError] = useState("");
  const act = (run: typeof OpenFile) => () => void run(file.profileId, file.conversationId, ...refArgs(file.ref)).then(() => setError(""), (err: { message?: string }) => setError(err.message ?? String(err)));
  const ext = extension(file.name);
  const meta = `${file.name} · ${size(file.bytes)}`;
  if (kind === "video" && !posterFailed) {
    const item: LightboxItem = { src: file.src, label: file.name, mime: file.mime, bytes: file.bytes };
    return (
      <Tooltip text={meta}>
        <button type="button" class="file-video" data-lightbox={JSON.stringify(item)} aria-label={`Play ${file.name}`} onClick={(e) => openLightbox(e.currentTarget)}>
          <video src={`${file.src}#t=0.1`} preload="metadata" muted playsInline onError={() => setPosterFailed(true)} />
          <span class="file-play">
            <Icon name="play" size={14} />
          </span>
        </button>
      </Tooltip>
    );
  }
  const primary =
    kind === "text"
      ? (e: MouseEvent) => void openViewer(file, e.currentTarget as HTMLElement)
      : kind === "video"
        ? (e: MouseEvent) => openLightbox(e.currentTarget as HTMLElement)
        : act(OpenFile);
  const label = kind === "text" ? `View ${file.name}` : kind === "video" ? `Play ${file.name}` : `Open ${file.name}`;
  const lightbox = kind === "video" ? JSON.stringify({ src: file.src, label: file.name, mime: file.mime, bytes: file.bytes }) : undefined;
  return (
    <span class="file-card" data-kind={kind}>
      <Tooltip text={meta}>
        <button type="button" class="file-main" aria-label={label} data-lightbox={lightbox} onClick={primary}>
          <span class="file-badge" aria-hidden="true">
            {kind === "pdf" ? "PDF" : ext && ext.length <= 4 ? ext.toUpperCase() : <Icon name={kindIcon[kind]} size={16} />}
          </span>
          <span class="file-text">
            <span class="file-name">{file.name}</span>
            <span class="file-size">{error || size(file.bytes)}</span>
          </span>
        </button>
      </Tooltip>
      {kind === "other" && (
        <span class="file-actions">
          <IconButton icon="external" dense label={`Open ${file.name}`} onClick={act(OpenFile)} />
          <IconButton icon="folder" dense label="Reveal in Finder" onClick={act(RevealFile)} />
        </span>
      )}
    </span>
  );
}
