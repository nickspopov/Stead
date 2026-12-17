// History of the open memory file (read-only): versions from Git, newest
// first, beside a comparison of the selected version with its previous
// version. No restore and no editing: memory is committed by the agent.

import { useEffect, useMemo } from "preact/hooks";
import type { MemoryFile, MemoryVersion, MemoryVersionPair } from "../bridge/types";
import { hhmm } from "../shell/time";
import type { ProfileStore } from "../state/profile";
import { Button } from "../ui/Button";
import { Segmented } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Tooltip } from "../ui/Tooltip";
import { diffLines, segments, type Diff, type DiffLine } from "./diff";
import { historyState, loadHistory, loadOlder, retryHistory, selectVersion, toggleGap } from "./versions";

const short = (commit: string) => commit.slice(0, 7);

const firstLine = (message: string) => message.split("\n", 1)[0].trim();

/** stamp: 14:02 today; Dec 3, 14:02 this year; Dec 3, 2025, 14:02 before. */
export function stamp(seconds: number, now = Date.now()): string {
  const d = new Date(seconds * 1000);
  const today = new Date(now);
  if (d.toDateString() === today.toDateString()) return hhmm(d.getTime());
  const sameYear = d.getFullYear() === today.getFullYear();
  return `${d.toLocaleDateString("en-US", { month: "short", day: "numeric", ...(sameYear ? {} : { year: "numeric" }) })}, ${hhmm(d.getTime())}`;
}

const fullStamp = (seconds: number) =>
  new Date(seconds * 1000).toLocaleString("en-US", { weekday: "short", month: "short", day: "numeric", year: "numeric", hour: "2-digit", minute: "2-digit", hour12: false });

const changeLabel = { added: "Added", modified: "Edited", deleted: "Deleted" } as const;

const lines = (n: number) => `${n} ${n === 1 ? "line" : "lines"}`;

function VersionRow({ store, version, index }: { store: ProfileStore; version: MemoryVersion; index: number }) {
  const h = historyState(store);
  const selected = h.selected.value === version.commit;
  const title = firstLine(version.message);
  return (
    <li>
      <button
        type="button"
        class={`mem-ver${selected ? " selected" : ""}`}
        data-commit={version.commit}
        aria-current={selected || undefined}
        onClick={() => void selectVersion(store, version.commit)}
      >
        <span class="mem-ver-msg">{title || <span class="mem-ver-none">No message</span>}</span>
        <span class="mem-ver-meta">
          <span class="mem-ver-when">{stamp(version.time)}</span>
          {version.author && <span class="mem-ver-who">{version.author}</span>}
          {index === 0 && version.change !== "deleted" ? (
            <span class="badge accent">Current</span>
          ) : version.change !== "modified" ? (
            <span class={`badge${version.change === "deleted" ? " err" : ""}`}>{changeLabel[version.change]}</span>
          ) : null}
        </span>
      </button>
    </li>
  );
}

/** onListKey moves the selection with the arrow keys, Home and End. */
function onListKey(store: ProfileStore, e: KeyboardEvent) {
  const h = historyState(store);
  const versions = h.versions.value;
  const at = versions.findIndex((v) => v.commit === h.selected.value);
  const to = e.key === "ArrowDown" ? at + 1 : e.key === "ArrowUp" ? at - 1 : e.key === "Home" ? 0 : e.key === "End" ? versions.length - 1 : null;
  if (to === null || to < 0 || to >= versions.length) return;
  e.preventDefault();
  const commit = versions[to].commit;
  void selectVersion(store, commit);
  (e.currentTarget as HTMLElement).querySelector<HTMLElement>(`[data-commit="${commit}"]`)?.focus();
}

function Versions({ store }: { store: ProfileStore }) {
  const h = historyState(store);
  const versions = h.versions.value;
  const count = versions.length;
  return (
    <section class="mem-hist-list" aria-label="Versions">
      <header class="mem-hist-cap">
        <span class="t1">Versions</span>
        {count > 0 && <span class="num">{h.next.value ? `${count}+` : count}</span>}
      </header>
      {h.error.value && count === 0 ? null : count === 0 && h.loading.value ? (
        <p class="mem-hist-note">Loading history…</p>
      ) : count === 0 ? (
        <p class="mem-hist-note">No recorded versions of this file.</p>
      ) : (
        <ol class="mem-vers" onKeyDown={(e) => onListKey(store, e)}>
          {versions.map((v, i) => (
            <VersionRow key={v.commit} store={store} version={v} index={i} />
          ))}
        </ol>
      )}
      {h.error.value && (
        <div class="mem-hist-error" role="alert">
          <p>{h.error.value}</p>
          <Button size="sm" onClick={() => retryHistory(store)}>
            Try again
          </Button>
        </div>
      )}
      {h.next.value && !h.error.value && (
        <div class="mem-hist-more">
          <Button variant="ghost" size="sm" disabled={h.loading.value} onClick={() => void loadOlder(store)}>
            {h.loading.value ? "Loading…" : "Show older versions"}
          </Button>
        </div>
      )}
      {count === 1 && !h.next.value && <p class="mem-hist-note">This is the only version.</p>}
    </section>
  );
}

/** compare builds the diff of a pair; absent content is an empty side. */
function compare(pair: MemoryVersionPair): Diff {
  return diffLines(pair.previous?.content?.text ?? "", pair.current.content?.text ?? "");
}

function Line({ line }: { line: DiffLine }) {
  const sign = line.kind === "add" ? "+" : line.kind === "del" ? "−" : "";
  return (
    <div class={`mem-dl ${line.kind}`}>
      <span class="mem-dl-no" aria-hidden="true">
        {line.old ?? ""}
      </span>
      <span class="mem-dl-no" aria-hidden="true">
        {line.new ?? ""}
      </span>
      <span class="mem-dl-sign" aria-hidden="true">
        {sign}
      </span>
      <span class="mem-dl-text">
        {line.kind !== "same" && <span class="sr-only">{line.kind === "add" ? "Added: " : "Removed: "}</span>}
        {line.text || (line.noEol ? "" : "\u200b")}
        {line.noEol && <span class="mem-dl-eol">No newline at end of file</span>}
      </span>
    </div>
  );
}

function DiffBody({ store, diff }: { store: ProfileStore; diff: Diff }) {
  const h = historyState(store);
  const full = h.view.value === "full";
  const segs = useMemo(() => segments(diff.lines), [diff]);
  if (full) {
    return (
      <div class="mem-diff" role="group" aria-label="Full file with changes">
        {diff.lines.map((l, i) => (
          <Line key={i} line={l} />
        ))}
      </div>
    );
  }
  return (
    <div class="mem-diff" role="group" aria-label="Changes">
      {segs.map((s) =>
        s.kind === "lines" || h.expanded.value.includes(s.from) ? (
          diff.lines.slice(s.from, s.to).map((l, i) => <Line key={s.from + i} line={l} />)
        ) : (
          <button key={`gap-${s.from}`} type="button" class="mem-gap" onClick={() => toggleGap(store, s.from)}>
            <Icon name="chevronUpDown" size={14} />
            <span>Show {lines(s.to - s.from)} unchanged</span>
          </button>
        ),
      )}
    </div>
  );
}

function Comparison({ store }: { store: ProfileStore }) {
  const h = historyState(store);
  const version = h.versions.value.find((v) => v.commit === h.selected.value);
  const pair = h.pair.value;
  const diff = useMemo(() => (pair ? compare(pair) : null), [pair]);
  if (!version) {
    return <section class="mem-hist-cmp" aria-label="Comparison" />;
  }
  const body = version.message.slice(version.message.indexOf("\n") + 1).trim();
  const hasBody = version.message.includes("\n") && body;
  const before = pair?.previous?.content;
  const after = pair?.current.content;
  const truncated = !!(before?.truncated || after?.truncated);
  const oldest = !h.next.value && h.versions.value[h.versions.value.length - 1] === version;
  let summary = "";
  if (pair && diff) {
    if (!after && !before) summary = "The file did not exist in this version.";
    else if (!after) summary = `Deleted · ${lines(diff.removed)} removed`;
    else if (!before) summary = `${oldest ? "First version" : "Added"} · ${lines(diff.added)}`;
    else if (!diff.added && !diff.removed) summary = "No text changes";
    else summary = `${diff.added ? `+${diff.added}` : ""}${diff.added && diff.removed ? " " : ""}${diff.removed ? `−${diff.removed}` : ""} ${diff.added + diff.removed === 1 ? "line" : "lines"} vs previous version`;
  }
  return (
    <section class="mem-hist-cmp" aria-label="Comparison">
      <header class="mem-ver-head">
        <h3 class="mem-ver-title">{firstLine(version.message) || "No message"}</h3>
        <p class="mem-ver-facts">
          {version.author && <span>{version.author}</span>}
          <span>{fullStamp(version.time)}</span>
          <Tooltip text={version.commit}>
            <span class="mono" tabIndex={0}>
              {short(version.commit)}
            </span>
          </Tooltip>
        </p>
        {hasBody && <p class="mem-ver-body">{body}</p>}
      </header>
      <div class="mem-cmp-bar">
        <span class="mem-cmp-sum" role="status">
          {h.pairLoading.value ? "Loading version…" : summary}
        </span>
        {before && after && (
          <Segmented
            label="Comparison view"
            value={h.view.value}
            options={[
              { value: "changes", label: "Changes" },
              { value: "full", label: "Full file" },
            ]}
            onChange={(v) => (h.view.value = v)}
          />
        )}
      </div>
      {h.pairError.value && (
        <div class="mem-hist-error" role="alert">
          <p>Could not load this version: {h.pairError.value}</p>
          <Button size="sm" onClick={() => retryHistory(store)}>
            Try again
          </Button>
        </div>
      )}
      {truncated && <p class="mem-hist-note">A version is larger than the reading limit; the comparison covers only its captured part.</p>}
      {diff && !diff.exact && <p class="mem-hist-note">Large change: shown as the removed and the added text instead of line by line.</p>}
      {diff && diff.lines.length > 0 && <DiffBody store={store} diff={diff} />}
    </section>
  );
}

/** HistoryView shows the versions of file at the revision it was read at. */
export function HistoryView({ store, file }: { store: ProfileStore; file: MemoryFile }) {
  useEffect(() => {
    void loadHistory(store, file.revision, file.path);
  }, [store, file.revision, file.path]);
  return (
    <div class="mem-hist">
      <Versions store={store} />
      <Comparison store={store} />
    </div>
  );
}
