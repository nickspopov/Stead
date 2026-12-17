// Memory page (spec §3.4): Files | Insights. Files is the committed tree (260 px)
// beside the reader (measure 720) with Rendered | Source and Copy; on a phone one
// of them at a time (data-open), Back closes the file (shell/phone.tsx). Read-only.
// A dot marks files changed since the owner last opened them; a newer revision
// never replaces the open file: "Newer revision · View" rereads it on request.
// History (clock button) lists the file's versions from Git and compares the
// selected one with its previous version (history.tsx), still read-only.
// Insights shows explicit agent reads: 30 days of activity and every file, by
// popularity or recency. Stats are reread on page and tab entry and on Refresh.

import { useEffect, useMemo } from "preact/hooks";
import type { MemoryDay, MemoryEntry, MemoryStat, MemoryStats } from "../bridge/types";
import * as bridge from "../bridge/wails";
import type { SectionProps } from "../shell/slots";
import { announce } from "../shell/state";
import { hhmm, relative, sameLocalDay } from "../shell/time";
import type { ProfileStore } from "../state/profile";
import { Button, IconButton } from "../ui/Button";
import { Segmented } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Tooltip } from "../ui/Tooltip";
import { HistoryView } from "./history";
import { openTarget, renderMarkdown } from "./markdown";
import {
  changed,
  dirOf,
  entryOf,
  indexPath,
  loadMemory,
  memoryState,
  newerFile,
  refreshStats,
  selectFile,
  showTab,
  statOf,
  toggleDir,
} from "./state";
import { historyState, showHistory } from "./versions";

const short = (revision: string) => revision.slice(0, 7);

const ago = (seconds?: number) => (seconds ? relative(new Date(seconds * 1000).toISOString()) : "");

/** when: 14:02 today, else Nov 25, 14:02. */
const when = (ms: number) =>
  sameLocalDay(new Date(ms).toISOString()) ? hhmm(ms) : `${new Date(ms).toLocaleDateString("en-US", { month: "short", day: "numeric" })}, ${hhmm(ms)}`;

/** day: a UTC calendar day "2026-12-03" as Dec 3. */
const day = (date: string) => new Date(`${date}T00:00:00Z`).toLocaleDateString("en-US", { month: "short", day: "numeric", timeZone: "UTC" });

const date = (seconds: number) => new Date(seconds * 1000).toLocaleDateString("en-US", { month: "short", day: "numeric", year: "numeric", timeZone: "UTC" });

const compactFormat = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });
const compact = (n: number) => compactFormat.format(n);

const reads = (n: number) => `${n} ${n === 1 ? "read" : "reads"}`;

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
  const history = historyState(store).open.value;
  if (!path) {
    return <p class="mem-empty">Select a file. Memory is committed by the agent and is read-only here.</p>;
  }
  const last = entryOf(store, path)?.last_edited;
  const meta = [path !== nameOf(path) && path, file && `rev ${short(file.revision)}`, last && `changed ${when(last * 1000)}`].filter(Boolean).join(" · ");
  return (
    <article class="mem-file" aria-label={nameOf(path)} data-mode={history ? "history" : "file"}>
      <header class="mem-head">
        <h2 class="mem-name t1">{nameOf(path)}</h2>
        {!history && (
          <Segmented
            label="View"
            value={s.view.value}
            options={[
              { value: "rendered", label: "Rendered" },
              { value: "source", label: "Source" },
            ]}
            onChange={(v) => (s.view.value = v)}
          />
        )}
        <IconButton icon="clock" label={history ? "Hide history" : "Show history"} on={history} disabled={!file} onClick={() => file && showHistory(store, !history, file.revision, file.path)} />
        {!history && <IconButton icon="copy" label="Copy source" disabled={!file} onClick={() => file && copy(file.content.text)} />}
      </header>
      <p class="mem-meta t1">{meta}</p>
      {!history && <ReadStats store={store} path={path} />}
      {newerFile(store) && (
        <p class="mem-newer" role="status">
          <span>Newer revision</span>
          <Button variant="ghost" size="sm" onClick={() => void selectFile(store, path)}>
            View
          </Button>
        </p>
      )}
      {history && file ? (
        <HistoryView store={store} file={file} />
      ) : (
        <>
          {file?.content.truncated && (
            <p class="mem-note">
              Captured preview: {new TextEncoder().encode(file.content.text).length} of {file.content.bytes} bytes.
            </p>
          )}
          {file && (s.view.value === "rendered" ? <Rendered text={file.content.text} /> : <pre class="memory-source">{file.content.text}</pre>)}
        </>
      )}
    </article>
  );
}

/** ReadStats tells the open file's reads apart from loading, failed and unknown statistics. */
function ReadStats({ store, path }: { store: ProfileStore; path: string }) {
  const s = memoryState(store);
  const stats = s.stats.value;
  const stat = statOf(store, path);
  if (!stats) {
    const note = s.statsError.value ? "Reads unavailable." : s.statsLoading.value ? "Loading reads…" : "";
    return note ? <p class="mem-reads-note">{note}</p> : null;
  }
  if (!stat) {
    return <p class="mem-reads-note">Reads unknown for this file.</p>;
  }
  return (
    <div class="mem-reads">
      {s.statsError.value && <p class="mem-reads-note">Could not refresh reads. Showing previous counts.</p>}
      {stat.always_loaded && <AlwaysLoaded />}
      {stat.reads === 0 ? (
        <p class="mem-reads-note">No reads since tracking started {date(stats.tracking_since)}.</p>
      ) : (
        <dl class="mem-facts">
          <div>
            <dt>Total</dt>
            <dd class="num">{stat.reads}</dd>
          </div>
          <div>
            <dt>7 days</dt>
            <dd class="num">{stat.reads_7d}</dd>
          </div>
          <div>
            <dt>30 days</dt>
            <dd class="num">{stat.reads_30d}</dd>
          </div>
          {stat.last_read && (
            <div>
              <dt>Last read</dt>
              <dd>{when(stat.last_read * 1000)}</dd>
            </div>
          )}
        </dl>
      )}
    </div>
  );
}

function AlwaysLoaded() {
  return (
    <Tooltip text="A root note: in every prompt, so it never counts as unread.">
      <span class="badge accent" tabIndex={0}>
        Always loaded
      </span>
    </Tooltip>
  );
}

/** Activity is the 30-day chart; every bar carries its date and value for assistive technology. */
function Activity({ days }: { days: MemoryDay[] }) {
  const max = Math.max(1, ...days.map((d) => d.reads));
  const total = days.reduce((n, d) => n + d.reads, 0);
  return (
    <figure class="mem-chart">
      <figcaption class="mem-chart-cap">
        <span class="t1">Reads per day</span>
        <span class="num">{reads(total)} in 30 days</span>
      </figcaption>
      <div class="mem-chart-plot">
        <span class="mem-chart-max num" aria-hidden="true">
          {max}
        </span>
        <ol class="mem-bars" aria-label="Reads per day, last 30 days (UTC)">
          {days.map((d) => (
            <li key={d.date} class="mem-day">
              <Tooltip text={`${day(d.date)} · ${reads(d.reads)}`}>
                <span class="mem-stem" aria-hidden="true">
                  <i class={d.reads ? undefined : "zero"} style={{ height: `${(d.reads / max) * 100}%` }} />
                </span>
              </Tooltip>
              <span class="sr-only">
                {day(d.date)}: {reads(d.reads)}
              </span>
            </li>
          ))}
        </ol>
      </div>
      {days.length > 0 && (
        <div class="mem-chart-axis" aria-hidden="true">
          <span>{day(days[0].date)}</span>
          <span>{day(days[days.length - 1].date)}</span>
        </div>
      )}
    </figure>
  );
}

const unread = (e: MemoryStat) => e.reads === 0 && !e.always_loaded;

const order = {
  popular: (a: MemoryStat, b: MemoryStat) => b.reads_30d - a.reads_30d || b.reads - a.reads || a.path.localeCompare(b.path),
  recent: (a: MemoryStat, b: MemoryStat) => (b.last_read ?? 0) - (a.last_read ?? 0) || a.path.localeCompare(b.path),
};

function Counter({ label, value }: { label: string; value: number }) {
  return (
    <div class="mem-counter">
      <dt>{label}</dt>
      <dd class="num">
        <Tooltip text={String(value)}>
          <span tabIndex={0}>{compact(value)}</span>
        </Tooltip>
      </dd>
    </div>
  );
}

function InsightRow({ store, stat }: { store: ProfileStore; stat: MemoryStat }) {
  const dir = stat.path.includes("/") ? stat.path.slice(0, stat.path.lastIndexOf("/") + 1) : "";
  return (
    <tr>
      <th scope="row">
        <button type="button" class="mem-open" data-path={stat.path} onClick={() => void selectFile(store, stat.path)}>
          <span class="mem-open-name">
            {dir && <span class="mem-open-dir">{dir}</span>}
            {nameOf(stat.path)}
          </span>
          {stat.always_loaded && <span class="badge accent">Always loaded</span>}
        </button>
      </th>
      <td class="num">{compact(stat.reads_30d)}</td>
      <td class="num mem-col-total">{compact(stat.reads)}</td>
      <td class="mem-col-last">{stat.last_read ? ago(stat.last_read) : stat.always_loaded ? "—" : "Never"}</td>
    </tr>
  );
}

function InsightsBody({ store, stats }: { store: ProfileStore; stats: MemoryStats }) {
  const s = memoryState(store);
  const entries = stats.entries.filter((e) => !s.unread.value || unread(e)).sort(order[s.sort.value]);
  return (
    <>
      <dl class="mem-counters">
        <Counter label="Files" value={stats.total} />
        <Counter label="Reads (30 days)" value={stats.days.reduce((n, d) => n + d.reads, 0)} />
        <Counter label="Files read (30 days)" value={stats.entries.filter((e) => e.reads_30d > 0).length} />
        <Counter label="Unread" value={stats.entries.filter(unread).length} />
      </dl>
      <Activity days={stats.days} />
      <div class="mem-ins-tools">
        <Segmented
          label="Sort"
          value={s.sort.value}
          options={[
            { value: "popular", label: "Most read" },
            { value: "recent", label: "Recent" },
          ]}
          onChange={(v) => (s.sort.value = v)}
        />
        <label class="mem-check">
          <input type="checkbox" checked={s.unread.value} onChange={(e) => (s.unread.value = (e.currentTarget as HTMLInputElement).checked)} />
          <span>Unread only</span>
        </label>
        <span class="mem-since">Tracking since {date(stats.tracking_since)}</span>
      </div>
      {stats.entries.length === 0 ? (
        <p class="mem-note">No committed memory</p>
      ) : entries.length === 0 ? (
        <p class="mem-note">No unread deferred files (roots excluded).</p>
      ) : (
        <table class="mem-table">
          <thead>
            <tr>
              <th scope="col">File</th>
              <th scope="col" class="num">
                30 days
              </th>
              <th scope="col" class="num mem-col-total">
                Total
              </th>
              <th scope="col" class="mem-col-last">
                Last read
              </th>
            </tr>
          </thead>
          <tbody>
            {entries.map((e) => (
              <InsightRow key={e.path} store={store} stat={e} />
            ))}
          </tbody>
        </table>
      )}
      <p class="mem-foot">
        Explicit reads by agents with memory access, counted since {date(stats.tracking_since)}; days in UTC. Always-loaded root notes are in every prompt and never count as unread.
      </p>
    </>
  );
}

function Insights({ store }: SectionProps) {
  const s = memoryState(store);
  const stats = s.stats.value;
  // Without a tree there is no revision to read statistics at: its error is the reason.
  const failure = s.statsError.value || (!s.revision.value && s.error.value);
  return (
    <div class="mem-insights">
      <div class="mem-ins">
        {failure && (
          <p class="mem-error" role="alert">
            {stats ? "Could not refresh insights: " : "Could not load insights: "}
            {failure}
          </p>
        )}
        {stats ? <InsightsBody store={store} stats={stats} /> : !failure && <p class="mem-empty">Loading insights…</p>}
      </div>
    </div>
  );
}

/** MemorySection is the Memory page body: Files (tree and reader) or Insights. */
export function MemorySection({ store }: SectionProps) {
  const s = memoryState(store);
  useEffect(() => {
    void (s.revision.peek() ? refreshStats(store) : loadMemory(store));
  }, [store]);
  const tab = s.tab.value;
  return (
    <section class="mem" aria-label="Memory" data-open={s.selected.value ? "file" : "list"} data-tab={tab}>
      <div class="mem-bar">
        <Segmented
          label="Memory view"
          value={tab}
          options={[
            { value: "files", label: "Files" },
            { value: "insights", label: "Insights" },
          ]}
          onChange={(v) => showTab(store, v)}
        />
        <span class="mem-bar-status" role="status">
          {s.statsLoading.value ? "Updating reads…" : ""}
        </span>
        <IconButton icon="refresh" label="Refresh reads" disabled={!s.revision.value || s.statsLoading.value} onClick={() => void refreshStats(store)} />
      </div>
      {tab === "files" ? (
        <div class="mem-files">
          <MemoryTree store={store} />
          <div class="mem-reader">
            {s.error.value && (
              <p class="mem-error" role="alert">
                {s.error.value}
              </p>
            )}
            <Reader store={store} />
          </div>
        </div>
      ) : (
        <Insights store={store} />
      )}
    </section>
  );
}
