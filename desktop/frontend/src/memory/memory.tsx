// Memory page (spec §3.4): the committed tree (260 px) beside the reader
// (measure 720) with Rendered | Source and Copy; on a phone one of them at a time
// (data-open), Back closes the file (shell/phone.tsx). Read-only. A dot marks files
// changed since the owner last opened them; a newer revision never replaces
// the open file: "Newer revision · View" rereads it on request.

import { useEffect, useMemo } from "preact/hooks";
import type { MemoryEntry } from "../bridge/types";
import * as bridge from "../bridge/wails";
import type { SectionProps } from "../shell/slots";
import { announce } from "../shell/state";
import { hhmm, relative, sameLocalDay } from "../shell/time";
import type { ProfileStore } from "../state/profile";
import { Button, IconButton } from "../ui/Button";
import { Segmented } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Tooltip } from "../ui/Tooltip";
import { openTarget, renderMarkdown } from "./markdown";
import { changed, dirOf, entryOf, indexPath, loadMemory, memoryState, newerFile, selectFile, toggleDir } from "./state";

const short = (revision: string) => revision.slice(0, 7);

const ago = (seconds?: number) => (seconds ? relative(new Date(seconds * 1000).toISOString()) : "");

/** when: 14:02 today, else Nov 25, 14:02. */
const when = (ms: number) =>
  sameLocalDay(new Date(ms).toISOString()) ? hhmm(ms) : `${new Date(ms).toLocaleDateString("en-US", { month: "short", day: "numeric" })}, ${hhmm(ms)}`;

const nameOf = (path: string) => dirOf(path).split("/").pop() ?? path;

const indent = (depth: number) => ({ paddingLeft: `calc(var(--s2) + ${depth} * var(--s4))` });

function copy(text: string) {
  navigator.clipboard.writeText(text).then(
    () => announce("Copied."),
    () => announce("Copy failed."),
  );
}

function FileRow({ store, path, description, entry, depth }: { store: ProfileStore; path: string; description?: string; entry?: MemoryEntry; depth: number }) {
  const s = memoryState(store);
  const selected = s.selected.value === path;
  const fresh = !!entry && changed(store, entry);
  return (
    <Tooltip text={description || path}>
      <button
        type="button"
        data-item
        data-path={path}
        class={`row mem-row${selected ? " selected" : ""}`}
        style={indent(depth)}
        aria-current={selected || undefined}
        aria-label={fresh ? `${nameOf(path)}, changed since you opened it` : undefined}
        onClick={() => void selectFile(store, path)}
      >
        <span class="lead" />
        <span class="lbl">{nameOf(path)}</span>
        <span class="trail">
          {fresh && <span class="mem-new" aria-hidden="true" />}
          <span class="mem-age">{ago(entry?.last_edited)}</span>
        </span>
      </button>
    </Tooltip>
  );
}

function Dir({ store, dir, depth }: { store: ProfileStore; dir: string; depth: number }) {
  const listing = memoryState(store).listings.value[dir];
  if (!listing) {
    return null;
  }
  return (
    <>
      {listing.index && !listing.entries.some((e) => e.path === indexPath(dir)) && (
        <FileRow store={store} path={indexPath(dir)} description={dir ? `${dir}/ index` : "Root index"} depth={depth} />
      )}
      {listing.entries.map((e) =>
        e.directory ? <DirRow key={e.path} store={store} entry={e} depth={depth} /> : <FileRow key={e.path} store={store} path={e.path} description={e.description} entry={e} depth={depth} />,
      )}
      {listing.total > listing.entries.length && (
        <p class="mem-note" style={indent(depth)}>
          {listing.total - listing.entries.length} more not listed
        </p>
      )}
    </>
  );
}

function DirRow({ store, entry, depth }: { store: ProfileStore; entry: MemoryEntry; depth: number }) {
  const dir = dirOf(entry.path);
  const open = memoryState(store).expanded.value.includes(dir);
  return (
    <>
      <Tooltip text={entry.description || entry.path}>
        <button type="button" data-item data-path={entry.path} class="row mem-row" style={indent(depth)} aria-expanded={open} onClick={() => void toggleDir(store, dir)}>
          <span class="lead">
            <Icon name={open ? "chevronDown" : "chevronRight"} size={14} />
          </span>
          <span class="lbl">{nameOf(entry.path)}/</span>
          <span class="trail">
            <span class="mem-age">{ago(entry.last_edited)}</span>
          </span>
        </button>
      </Tooltip>
      {open && <Dir store={store} dir={dir} depth={depth + 1} />}
    </>
  );
}

/** filtered lists every loaded path containing the filter, files and directory indexes alike. */
function filtered(store: ProfileStore, filter: string): { path: string; description?: string; entry?: MemoryEntry }[] {
  const needle = filter.toLowerCase();
  const out = new Map<string, { path: string; description?: string; entry?: MemoryEntry }>();
  for (const [dir, listing] of Object.entries(memoryState(store).listings.value)) {
    if (listing.index) {
      out.set(indexPath(dir), { path: indexPath(dir) });
    }
    for (const e of listing.entries) {
      if (!e.directory) {
        out.set(e.path, { path: e.path, description: e.description, entry: e });
      }
    }
  }
  return [...out.values()].filter((e) => e.path.toLowerCase().includes(needle)).sort((a, b) => a.path.localeCompare(b.path));
}

export function MemoryTree({ store }: SectionProps) {
  const s = memoryState(store);
  const root = s.listings.value[""];
  const filter = s.filter.value.trim();
  return (
    <nav class="mem-tree" aria-label="Memory files">
      <div class="mem-tree-head">
        <label class="mem-search">
          <Icon name="search" size={14} />
          <input
            class="mem-filter"
            type="search"
            placeholder="Filter paths"
            aria-label="Filter memory paths"
            value={s.filter.value}
            onInput={(e) => (s.filter.value = (e.currentTarget as HTMLInputElement).value)}
          />
        </label>
      </div>
      <div class="mem-list">
        {root && !root.index && root.entries.length === 0 ? (
          <p class="mem-note">No committed memory</p>
        ) : filter ? (
          <>
            {filtered(store, filter).map((e) => (
              <FileRow key={e.path} store={store} path={e.path} description={e.description} entry={e.entry} depth={0} />
            ))}
            <p class="mem-note">Filters loaded directories only.</p>
          </>
        ) : (
          <Dir store={store} dir="" depth={0} />
        )}
      </div>
      {s.revision.value && (
        <div class="mem-rev">
          <Tooltip text={s.revision.value}>
            <span class="mono t1" tabIndex={0}>
              rev {short(s.revision.value)}
            </span>
          </Tooltip>
        </div>
      )}
    </nav>
  );
}

/** body drops a leading frontmatter block; Source shows the file as committed. */
const body = (text: string) => text.replace(/^---\n[\s\S]*?\n---\n/, "");

function Rendered({ text }: { text: string }) {
  const rendered = useMemo(() => renderMarkdown(body(text)), [text]);
  // Clicks on the sanitized HTML: code Copy/Wrap and http(s) links through OpenURL.
  function onClick(e: MouseEvent) {
    const target = e.target as Element;
    const button = target.closest("button[data-action]");
    if (button) {
      if (button.getAttribute("data-action") === "copy") {
        copy(rendered.codes[Number(button.getAttribute("data-code"))] ?? "");
      } else {
        button.closest(".code-block")?.classList.toggle("wrap");
      }
      return;
    }
    const anchor = target.closest("a");
    if (anchor) {
      e.preventDefault();
      const url = openTarget(anchor);
      if (url) {
        bridge.OpenURL(url).catch((err) => announce(err.message));
      }
    }
  }
  return <div class="md memory-md" onClick={onClick} dangerouslySetInnerHTML={{ __html: rendered.html }} />;
}

function Reader({ store }: SectionProps) {
  const s = memoryState(store);
  const file = s.file.value;
  const path = s.selected.value;
  if (!path) {
    return <p class="mem-empty">Select a file. Memory is committed by the agent and is read-only here.</p>;
  }
  const last = entryOf(store, path)?.last_edited;
  const meta = [path !== nameOf(path) && path, file && `rev ${short(file.revision)}`, last && `changed ${when(last * 1000)}`].filter(Boolean).join(" · ");
  return (
    <article class="mem-file" aria-label={nameOf(path)}>
      <header class="mem-head">
        <h2 class="mem-name t1">{nameOf(path)}</h2>
        <Segmented
          label="View"
          value={s.view.value}
          options={[
            { value: "rendered", label: "Rendered" },
            { value: "source", label: "Source" },
          ]}
          onChange={(v) => (s.view.value = v)}
        />
        <IconButton icon="copy" label="Copy source" disabled={!file} onClick={() => file && copy(file.content.text)} />
      </header>
      <p class="mem-meta t1">{meta}</p>
      {newerFile(store) && (
        <p class="mem-newer" role="status">
          <span>Newer revision</span>
          <Button variant="ghost" size="sm" onClick={() => void selectFile(store, path)}>
            View
          </Button>
        </p>
      )}
      {file?.content.truncated && (
        <p class="mem-note">
          Captured preview: {new TextEncoder().encode(file.content.text).length} of {file.content.bytes} bytes.
        </p>
      )}
      {file && (s.view.value === "rendered" ? <Rendered text={file.content.text} /> : <pre class="memory-source">{file.content.text}</pre>)}
    </article>
  );
}

/** MemorySection is the Memory page body: tree and reader. */
export function MemorySection({ store }: SectionProps) {
  const s = memoryState(store);
  useEffect(() => {
    void loadMemory(store);
  }, [store]);
  return (
    <section class="mem" aria-label="Memory" data-open={s.selected.value ? "file" : "list"}>
      <MemoryTree store={store} />
      <div class="mem-reader">
        {s.error.value && (
          <p class="mem-error" role="alert">
            {s.error.value}
          </p>
        )}
        <Reader store={store} />
      </div>
    </section>
  );
}
