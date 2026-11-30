// The ⌘K palette (spec §3.6): conversations, actions, running work, memory,
// messages and diagnostics in one keyboard list; an empty query shows what
// needs the owner, recent conversations and running work. ⌘F opens it scoped
// to the loaded transcript. Commands come from the shared dispatcher; disabled
// ones say why.

import { render } from "preact";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { Conversation } from "../bridge/types";
import { isStale } from "../bridge/wails";
import { commands, type Command } from "../commands/dispatcher";
import { homeOf } from "../conversation/pane";
import { openPanel } from "../panel/state";
import { leave } from "../ui/leave";
import { score } from "../picker/fuzzy";
import { conversationTitle, info, selectConversation, shownConversation, switchProfile } from "../shell/data";
import { commandContext, openModelPicker } from "../shell/keys";
import { relative } from "../shell/time";
import { attention } from "../state/attention";
import { activeProfileId, activeStore, profiles, type ProfileStore } from "../state/profile";
import { transcript } from "../state/transcript";
import { reading, readingKey } from "../transcript/reading";
import { Icon, type IconName } from "../ui/icons";
import { splitPath } from "../ui/Path";
import { trapTab } from "../ui/focus";
import { workData } from "../work/state";
import { MemorySearch, Search } from "./api";
import { closePalette, palette } from "./state";
import "../ui/palette.css";

export interface Entry {
  key: string;
  section: string;
  icon: IconName;
  label: string;
  /** Mono context after the label; it truncates before the label does. */
  detail?: string;
  /** Right column: shortcut or age. */
  hint?: string;
  /** Why the entry cannot run now; disabled entries are shown but skipped. */
  disabled?: string;
  run: () => void;
}

/** Group order of a query; an empty query uses Needs you · Recent · Running now. */
export const sectionOrder = ["Needs you", "Recent", "Conversations", "Actions", "Running now", "Memory files", "Messages", "Diagnostics", "Profiles", "Loaded transcript"];

/** Commands that show the agent's internals; every other command is an action. */
const diagnostics = new Set(["kernel", "capabilities", "daemon", "diagnostics", "context-policy", "host-processes"]);

const commandIcons: Record<string, IconName> = {
  new: "compose",
  model: "brain",
  stop: "stop",
  compact: "layers",
  context: "info",
  agent: "bot",
  theme: "sliders",
  appearance: "sliders",
  "copy-cwd": "copy",
  latest: "arrowDown",
  panel: "panelRight",
  sidebar: "panelLeft",
  details: "info",
  "go-conversations": "message",
  "go-now": "activity",
  "go-memory": "book",
  memory: "book",
  "host-processes": "cpu",
  kernel: "terminal",
  skills: "layers",
  mcp: "branch",
  models: "brain",
  "cancel-queued": "x",
  "writing-mode": "compose",
};

const conversationLimit = 8;
const searchDelayMs = 150;
const minSearch = 2;

/** fuzzy scores every query token against the best of fields; null when a token matches none. */
export function fuzzy(query: string, fields: string[]): number | null {
  let total = 0;
  for (const token of query.trim().split(/\s+/).filter(Boolean)) {
    const best = Math.max(...fields.map((f) => score(token, f) ?? -Infinity));
    if (best === -Infinity) {
      return null;
    }
    total += best;
  }
  return total;
}

/**
 * ranked filters items by the query and orders them by fuzzy score, then by
 * recency (newest first, when given), then by input order. An empty query keeps
 * every item in recency (or input) order.
 */
export function ranked<T>(items: readonly T[], query: string, fields: (item: T) => string[], limit: number, recency?: (item: T) => number): T[] {
  const empty = !query.trim();
  return items
    .map((item, index) => ({ item, index, score: empty ? 0 : fuzzy(query, fields(item)), at: recency?.(item) ?? 0 }))
    .filter((x): x is { item: T; index: number; score: number; at: number } => x.score !== null)
    .sort((a, b) => b.score - a.score || b.at - a.at || a.index - b.index)
    .slice(0, limit)
    .map((x) => x.item);
}

const activity = (c: Conversation) => (c.last_activity_at ? Date.parse(c.last_activity_at) : 0);

function cwdLabel(cwd: string): string {
  const { head, tail } = splitPath(cwd, homeOf(cwd));
  return head + tail;
}

/** reveal scrolls the transcript row of a message into view once it is rendered; the pane enters READING (spec §5.4). */
export function reveal(messageId: number): void {
  const selector = `.transcript-scroll .item[data-id="${messageId}"]`;
  const show = () => {
    const el = document.querySelector<HTMLElement>(selector);
    const store = activeStore.value;
    const id = shownConversation(store)?.id;
    if (el && id) {
      reading(readingKey(store.profileId, id)).reveal(el);
    }
    return !!el;
  };
  if (show()) {
    return;
  }
  const observer = new MutationObserver(() => show() && observer.disconnect());
  observer.observe(document.body, { childList: true, subtree: true });
  setTimeout(() => observer.disconnect(), 5000);
}

function commandBlock(command: Command, capabilities: readonly string[], selected: Conversation | undefined): string | undefined {
  if (command.capability && !capabilities.includes(command.capability)) {
    return `Not available: the daemon does not report ${command.capability}`;
  }
  switch (command.id) {
    case "model":
      return !selected ? "Open a conversation first" : selected.writable ? undefined : "Read-only conversation";
    case "stop":
      return !selected ? "Open a conversation first" : selected.active ? undefined : "No run is active";
    case "copy-cwd":
      return !selected ? "Open a conversation first" : selected.cwd ? undefined : "No working directory";
    case "cancel-queued":
    case "compact":
    case "context":
    case "details":
    case "latest":
      return selected ? undefined : "Open a conversation first";
  }
  return undefined;
}

/** commandEntries lists the registered commands as Actions or Diagnostics. */
export function commandEntries(query: string, selected: Conversation | undefined): Entry[] {
  const capabilities = info.value?.capabilities ?? [];
  const list = ranked([...commands.value.values()], query, (c) => [c.title, c.id], Infinity);
  return list.map((command) => ({
    key: `cmd:${command.id}`,
    section: diagnostics.has(command.id) ? "Diagnostics" : "Actions",
    icon: commandIcons[command.id] ?? (diagnostics.has(command.id) ? "cpu" : "chevronRight"),
    label: command.title,
    hint: command.shortcut,
    disabled: commandBlock(command, capabilities, selected),
    run: () => (command.id === "model" ? void openModelPicker() : void command.run("", commandContext())),
  }));
}

function conversationEntry(c: Conversation, section: string): Entry {
  return {
    key: `conv:${c.id}`,
    section,
    icon: c.origin === "slack" ? "slack" : "message",
    label: conversationTitle(c),
    detail: c.origin === "slack" ? "Slack" : c.cwd ? cwdLabel(c.cwd) : undefined,
    hint: relative(c.last_activity_at),
    run: () => selectConversation(c.id),
  };
}

function conversationEntries(query: string): Entry[] {
  return ranked(activeStore.value.conversations.value, query, (c) => [conversationTitle(c), c.id], conversationLimit, activity).map((c) => conversationEntry(c, "Conversations"));
}

/** startEntries is the empty-query list: conversations that need the owner, then recent ones. */
function startEntries(store: ProfileStore): Entry[] {
  const selected = store.selected.value;
  const all = store.conversations.value;
  const needs = all.filter((c) => c.id !== selected && !c.active && attention(store.profileId, c.id));
  const recent = ranked(all.filter((c) => !needs.includes(c)), "", () => [], conversationLimit, activity);
  return [...needs.map((c) => conversationEntry(c, "Needs you")), ...recent.map((c) => conversationEntry(c, "Recent"))];
}

/** runningEntries lists running subagents and shells; each opens its conversation with the side panel on it. */
function runningEntries(query: string, store: ProfileStore): Entry[] {
  const work = workData(store).value;
  const agents = work.trees.flatMap((t) => t.agents.filter((a) => a.status === "running").map((a) => ({ a, rootId: t.root_id })));
  const shells = work.shells.filter((s) => s.running);
  return [
    ...ranked(agents, query, ({ a }) => [a.name, a.model], Infinity).map(({ a, rootId }) => ({
      key: `agent:${a.id}`,
      section: "Running now",
      icon: "users" as IconName,
      label: a.name,
      detail: a.activity || a.model.slice(a.model.lastIndexOf("/") + 1),
      hint: "subagent",
      run: () => {
        selectConversation(rootId);
        openPanel({ kind: "subagent", conversationId: rootId, childId: a.id });
      },
    })),
    ...ranked(shells, query, (s) => [s.command], Infinity).map((s) => ({
      key: `shell:${s.id}`,
      section: "Running now",
      icon: "terminal" as IconName,
      label: s.command,
      detail: s.cwd ? cwdLabel(s.cwd) : undefined,
      hint: "shell",
      run: () => {
        selectConversation(s.conversation_id);
        openPanel({ kind: "shell", conversationId: s.conversation_id, shellId: s.id });
      },
    })),
  ];
}

function profileEntries(query: string): Entry[] {
  return ranked(profiles.value, query, (p) => [p.name, p.id], Infinity).map((p) => ({
    key: `profile:${p.id}`,
    section: "Profiles",
    icon: "bot" as IconName,
    label: p.name,
    detail: p.id,
    disabled: p.id === activeProfileId.value ? "Active profile" : undefined,
    run: () => switchProfile(p.id),
  }));
}

/** localEntries is everything the palette lists without asking the daemon. */
export function localEntries(query: string, store: ProfileStore, selected: Conversation | undefined): Entry[] {
  if (!query.trim()) {
    return [...startEntries(store), ...runningEntries("", store)];
  }
  return [...conversationEntries(query), ...commandEntries(query, selected), ...runningEntries(query, store), ...(profiles.value.length > 1 ? profileEntries(query) : [])];
}

/** findEntries searches the loaded rows of the selected conversation (literal, case-insensitive). */
function findEntries(query: string): Entry[] {
  const store = activeStore.value;
  const id = store.selected.value;
  const q = query.trim().toLowerCase();
  if (!id || !q) {
    return [];
  }
  const out: Entry[] = [];
  for (const item of transcript(store.profileId, id).items.value) {
    if (item.kind !== "row") {
      continue;
    }
    const row = item.row;
    const text = row.step ? [row.step.code.text, row.step.stdout?.text, row.step.stderr?.text, row.step.error?.text].join("\n") : (row.text?.text ?? "");
    const at = text.toLowerCase().indexOf(q);
    if (at >= 0) {
      out.push({
        key: `find:${item.key}`,
        section: "Loaded transcript",
        icon: row.step ? "terminal" : "message",
        label: text.slice(Math.max(0, at - 40), at + 80).replace(/\s+/g, " "),
        detail: row.step ? "step" : row.kind,
        run: () => reveal(row.id),
      });
    }
  }
  return out.reverse().slice(0, 50);
}

interface Remote {
  query: string;
  entries: Entry[];
  error: string;
}

/** useRemote runs the daemon searches for a settled query of at least two characters. */
function useRemote(query: string, enabled: boolean): Remote | null {
  const [remote, setRemote] = useState<Remote | null>(null);
  useEffect(() => {
    const q = query.trim();
    const capabilities = info.value?.capabilities ?? [];
    if (!enabled || q.length < minSearch) {
      setRemote(null);
      return;
    }
    const store = activeStore.value;
    let live = true;
    const timer = setTimeout(async () => {
      const titles = new Map(store.conversations.value.map((c) => [c.id, c.title]));
      const [memory, messages] = await Promise.allSettled([
        capabilities.includes("memory.search") ? MemorySearch(store.profileId, q) : Promise.resolve(null),
        capabilities.includes("search") ? Search(store.profileId, q, 20) : Promise.resolve(null),
      ]);
      if (!live) {
        return;
      }
      const entries: Entry[] = [];
      const errors: string[] = [];
      if (memory.status === "fulfilled") {
        for (const m of memory.value?.matches ?? []) {
          entries.push({
            key: `mem:${m.path}`,
            section: "Memory files",
            icon: "book",
            label: m.path,
            detail: m.snippet.text.replace(/\s+/g, " "),
            run: () => void commands.value.get("memory")?.run(m.path, commandContext()),
          });
        }
      } else if (!isStale(memory.reason)) {
        errors.push(`Memory search failed: ${memory.reason?.message ?? memory.reason}`);
      }
      if (messages.status === "fulfilled") {
        for (const h of messages.value?.hits ?? []) {
          entries.push({
            key: `msg:${h.message_id}`,
            section: "Messages",
            icon: "search",
            label: h.snippet.text.replace(/\s+/g, " "),
            detail: titles.get(h.conversation_id) ?? `conversation ${h.conversation_id.slice(0, 8)}`,
            run: () => {
              selectConversation(h.conversation_id);
              reveal(h.message_id);
            },
          });
        }
      } else if (!isStale(messages.reason)) {
        errors.push(`Message search failed: ${messages.reason?.message ?? messages.reason}`);
      }
      setRemote({ query: q, entries, error: errors.join(" · ") });
    }, searchDelayMs);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [query, enabled]);
  return remote && remote.query === query.trim() ? remote : null;
}

export function Palette({ mode }: { mode: "all" | "find" }) {
  const id = useId();
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  // The closing copy fades out with the shared exit motion (src/ui/leave.ts).
  useLayoutEffect(() => () => leave(panel.current?.parentElement ?? null), []);
  const store = activeStore.value;
  const selected = store.conversations.value.find((c) => c.id === store.selected.value);
  const remote = useRemote(query, mode === "all");

  // Focus lands in the same commit as the panel, so a key pressed right after ⌘K reaches it.
  useLayoutEffect(() => input.current?.focus(), []);

  const work = workData(store).value;
  const local = useMemo(
    () => (mode === "find" ? findEntries(query) : localEntries(query, store, selected)),
    [mode, query, store, selected, commands.value, info.value, profiles.value, work],
  );
  const entries = [...local, ...(remote?.entries ?? [])].sort((a, b) => sectionOrder.indexOf(a.section) - sectionOrder.indexOf(b.section));
  const enabled = entries.filter((e) => !e.disabled);
  const current = enabled[Math.min(active, enabled.length - 1)];

  const run = (entry: Entry | undefined) => {
    if (!entry || entry.disabled) {
      return;
    }
    closePalette();
    entry.run();
  };

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.isComposing) {
      return;
    }
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closePalette();
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const n = enabled.length;
      if (n) {
        setActive((Math.min(active, n - 1) + (e.key === "ArrowDown" ? 1 : n - 1)) % n);
      }
    } else if (e.key === "Enter") {
      e.preventDefault();
      run(current);
    } else {
      trapTab(panel.current!, e);
    }
  };

  let lastSection = "";
  const scope = mode === "find" ? `Find in loaded transcript${selected ? ` · ${conversationTitle(selected)}` : ""}` : "";
  return (
    <div class="sheet-scrim palette-backdrop" onMouseDown={(e) => e.target === e.currentTarget && closePalette()}>
      <div ref={panel} class="palette" role="dialog" aria-modal="true" aria-label={mode === "find" ? "Find" : "Command palette"} onKeyDown={onKeyDown}>
        {scope && <div class="palette-scope t-caption muted t1">{scope}</div>}
        <label class="palette-search">
          <Icon name="search" />
          <input
            ref={input}
            class="palette-input"
            role="combobox"
            aria-expanded="true"
            aria-controls={`${id}-list`}
            aria-activedescendant={current ? `${id}-${current.key}` : undefined}
            placeholder={mode === "find" ? (selected ? "Find in the loaded rows…" : "Open a conversation to find in it") : "Search conversations, commands, memory…"}
            value={query}
            onInput={(e) => {
              setQuery(e.currentTarget.value);
              setActive(0);
            }}
          />
        </label>
        <ul id={`${id}-list`} class="palette-list" role="listbox" aria-label="Results">
          {entries.map((entry) => {
            const head = entry.section !== lastSection;
            lastSection = entry.section;
            return [
              head && (
                <li key={`h:${entry.section}`} role="presentation" class="palette-section t-caption muted">
                  {entry.section}
                </li>
              ),
              <li
                key={entry.key}
                id={`${id}-${entry.key}`}
                role="option"
                aria-selected={entry === current}
                aria-disabled={entry.disabled ? true : undefined}
                class={`palette-row mi${entry === current ? " active" : ""}${entry.disabled ? " disabled" : ""}`}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => run(entry)}
              >
                <Icon name={entry.icon} />
                <span class="lbl palette-label">{entry.label}</span>
                {entry.disabled ? <span class="id palette-reason">{entry.disabled}</span> : entry.detail && <span class="id mono palette-detail">{entry.detail}</span>}
                {entry.hint && <kbd class="r palette-hint">{entry.hint}</kbd>}
              </li>,
            ];
          })}
        </ul>
        {entries.length === 0 && <p class="palette-empty muted">{query.trim() ? "No matches" : mode === "find" ? "Type to find in the loaded rows" : "Nothing to show"}</p>}
        {remote?.error && <p class="palette-error error t1">{remote.error}</p>}
        <footer class="palette-foot t-caption muted">
          <span>
            <kbd class="kbd palette-key">↑</kbd>
            <kbd class="kbd palette-key">↓</kbd> move
          </span>
          <span>
            <kbd class="kbd palette-key">↵</kbd> open
          </span>
          <span>
            <kbd class="kbd palette-key">esc</kbd> close
          </span>
        </footer>
      </div>
    </div>
  );
}

function PaletteHost() {
  const open = palette.value;
  return open ? <Palette key={open.mode} mode={open.mode} /> : null;
}

/** installPalette mounts the palette host in its own root above the shell; returns the uninstaller. */
export function installPalette(): () => void {
  const root = document.createElement("div");
  root.className = "palette-root";
  document.body.appendChild(root);
  render(<PaletteHost />, root);
  return () => {
    render(null, root);
    root.remove();
    palette.value = null;
  };
}
