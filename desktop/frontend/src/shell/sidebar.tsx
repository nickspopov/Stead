// Left column (spec §2, §4.2): bar with search and new, the agent tile, the
// three destinations, the conversation list and host resources at the bottom.
import { signal } from "@preact/signals";
import { useEffect, useRef, useState } from "preact/hooks";
import { generation } from "../bridge/events";
import type { Conversation, Profile, Receipt } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { openPanel } from "../panel/state";
import { openPalette } from "../palette/state";
import { openNotice } from "../notifications/route";
import { attention, attentionRows, failureOf, profileAttention, readFrom, type AttentionKind } from "../state/attention";
import { prefs, setPref } from "../state/prefs";
import { activeProfileId, activeStore, connection, home, profiles, type ProfileStore } from "../state/profile";
import { Button, IconButton } from "../ui/Button";
import { Icon } from "../ui/icons";
import { Avatar, Count } from "../ui/labels";
import { List } from "../ui/List";
import { Mark } from "../ui/Mark";
import { Menu, type MenuItem } from "../ui/Popover";
import { Tooltip } from "../ui/Tooltip";
import { reading, readingKey } from "../transcript/reading";
import { newAgentOpen, ProfileNotice, stateHint, stateOf } from "./agents";
import { conversationTitle, info, isArchive, listKey, listsLoaded, loadArchives, refreshList, runningTitles, selectConversation, showArchive, switchProfile } from "./data";
import { openResident } from "../resident/open";
import { renameItems } from "./rename";
import { slots, workingIn } from "./slots";
import { agentOpen, announce, archivesOpen, createOpen, mutationBlock, phone, running, section, sections, settingsOpen } from "./state";
import { stateSentence } from "./tile";
import { fullDate, relative, sameLocalDay } from "./time";

const attentionLabels: Record<AttentionKind, string> = { reminder: "Reminder", failed: "Failed run", unread: "Unread output" };

export function AgentTile() {
  const [open, setOpen] = useState(false);
  const tile = useRef<HTMLButtonElement>(null);
  const store = activeStore.value;
  const list = profiles.value;
  const active = list.find((p) => p.id === activeProfileId.value);
  const online = connection.value === "connected" && (!active || stateOf(active) === "running");
  const titles = runningTitles(store);
  const lifecycle = active ? stateOf(active) : "running";
  // A host profile that is not running says its lifecycle state instead of Offline.
  const { word, rest } =
    lifecycle === "running" || connection.value !== "connected"
      ? stateSentence({ online, running: titles, subagents: slots.counts.subagents?.() ?? 0, needYou: profileAttention(store.profileId) })
      : { word: lifecycle[0].toUpperCase() + lifecycle.slice(1), rest: "" };
  // Another running agent with listed conversations that need the owner: the dot, the menu hint and a line each.
  const others = list.filter((p) => p.id !== activeProfileId.value && stateOf(p) === "running" && profileAttention(p.id) > 0);
  const items: MenuItem[] = [
    { id: "agent", icon: "info", label: "Agent details…", hint: phone.value ? undefined : "⌘,", onSelect: () => (agentOpen.value = true) },
    { id: "settings", icon: "sliders", label: "Settings", onSelect: () => (settingsOpen.value = true) },
    ...((info.value?.capabilities ?? []).includes("resident.manage") ? [{ id: "resident", icon: "home" as const, label: "Resident…", onSelect: () => void openResident() }] : []),
    // The switcher lists every profile, also a single one, with its state (spec §4.6).
    ...list.map((p, i) => ({
      id: `profile:${p.id}`,
      group: i === 0 ? "Switch agent" : undefined,
      label: p.name,
      checked: p.id === activeProfileId.value,
      hint:
        [stateHint(p), others.includes(p) ? "needs you" : "", !phone.value && i < 9 ? `⌥⌘${i + 1}` : ""].filter(Boolean).join(" · ") ||
        undefined,
      onSelect: () => switchProfile(p.id),
    })),
    ...(home.value?.root ? [{ id: "new-agent", icon: "plus" as const, label: "New agent…", onSelect: () => (newAgentOpen.value = true) }] : []),
  ];
  return (
    <>
      <button type="button" ref={tile} class="tile" aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Mark size={32} state={!online ? "offline" : titles.length ? "running" : "idle"} />
        <span class="who">
          <b class="t1">{active?.name ?? "Stead"}</b>
          <span class="t1 tile-state" aria-label={`${word}${rest}`}>
            <em class={word === "Working" ? "working" : undefined}>{word}</em>
            {titles.length && word === "Working" ? ` · ${titles.length} active` : rest}
          </span>
        </span>
        {others.length > 0 && <span class="dot new" aria-label="Another agent needs attention" />}
        <Icon name="chevronUpDown" size={14} />
      </button>
      {open && <Menu label="Agent" items={items} anchor={tile.current} onClose={() => setOpen(false)} />}
      {others.length > 0 && (
        <div class="attn-stack">
          {others.map((p) => (
            <AgentAttention key={p.id} profile={p} />
          ))}
        </div>
      )}
    </>
  );
}

const reasons: Record<AttentionKind, string> = { reminder: "Reminder", failed: "Run failed", unread: "New reply" };

/** The first due reminder's text, after the count when there are more. */
const reminderLine = (c: Conversation) => (c.reminders?.length ? (c.reminders.length > 1 ? `${c.reminders.length} reminders · ` : "") + c.reminders[0].text : "");

/**
 * AgentAttention is the line under the tile for another agent whose conversations
 * need the owner. The agent's name switches to it as the agent menu does; the
 * count unfolds the conversations in place, and opening one is seeing it.
 */
function AgentAttention({ profile }: { profile: Profile }) {
  const [open, setOpen] = useState(false);
  const rows = attentionRows(profile.id);
  const list = `attention-${profile.id}`;
  const count = `${rows.length} ${rows.length === 1 ? "conversation needs" : "conversations need"} you`;
  const label = `${profile.name}: ${count}`;
  return (
    <section class={`attn${open ? " open" : ""}`} aria-label={label}>
      <div class="attn-line">
        <button type="button" class="attn-agent" aria-label={`Switch to ${profile.name}`} onClick={() => switchProfile(profile.id)}>
          <Avatar name={profile.name} size={20} />
          <b class="t1">{profile.name}</b>
        </button>
        <button type="button" class="attn-toggle" aria-label={label} aria-expanded={open} aria-controls={open ? list : undefined} onClick={() => setOpen(!open)}>
          <Count n={rows.length} />
          <Icon name="chevronDown" size={12} />
        </button>
      </div>
      {open && (
        <ul id={list} class="attn-list">
          {rows.map(({ conversation: c, kind }) => {
            const title = conversationTitle(c, profile.id);
            const when = relative(c.last_activity_at);
            const reason = kind === "reminder" ? reminderLine(c) : kind === "failed" && failureOf(c) === "job" ? "Job failed" : reasons[kind];
            return (
              <li key={c.id}>
                <button
                  type="button"
                  class="attn-row"
                  aria-label={`${title} · ${kind === "reminder" ? `${reasons[kind]}: ` : ""}${reason}${when ? ` · ${when}` : ""}`}
                  onClick={() => void openNotice({ generation: generation.value, profile_id: profile.id, conversation_id: c.id }, "attention")}
                >
                  <span class={`dot ${leadTone(c, kind)}`} aria-hidden="true" />
                  <span class="attn-text">
                    <span class="t1">{title}</span>
                    <small class={kind === "failed" ? "err" : kind === "reminder" ? "t1" : undefined}>{reason}</small>
                  </span>
                  <span class="attn-time num">{when}</span>
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

export function Nav() {
  const store = activeStore.value;
  const counts: Record<string, number> = { now: slots.counts.now?.() ?? (running.value[store.profileId] ?? []).length };
  return (
    <nav class="nav" aria-label="Sections">
      {sections.map((s, i) => {
        const selected = section.value === s.id;
        const n = counts[s.id] ?? 0;
        return (
          <Tooltip key={s.id} text={s.label} shortcut={`⌘${i + 1}`} side="right">
            <button type="button" class={`nav-item${selected ? " sel" : ""}`} aria-current={selected ? "page" : undefined} onClick={() => (section.value = s.id)}>
              <Icon name={s.icon} />
              <span class="lbl t1">{s.label}</span>
              {n > 0 && <Count n={n} />}
            </button>
          </Tooltip>
        );
      })}
    </nav>
  );
}

interface Group {
  label: string;
  rows: Conversation[];
}

export const BACKGROUND_WINDOW_MS = 24 * 60 * 60 * 1000;

function backgroundReferenceMs(c: Conversation): number {
  const act = c.last_activity_at ? Date.parse(c.last_activity_at) : NaN;
  const since = c.background_since ? Date.parse(c.background_since) : NaN;
  const a = Number.isNaN(act) ? 0 : act;
  const s = Number.isNaN(since) ? 0 : since;
  return Math.max(a, s);
}

/**
 * inBackgroundSection reports whether a Background conversation belongs in the
 * Background section at time `now`: while active or working, or within a rolling 24h
 * window from max(background_since, last_activity_at). Idle conversations older
 * than 24h move to Earlier while retaining background=true.
 */
export function inBackgroundSection(c: Conversation, now = Date.now(), working = false): boolean {
  if (!c.background) {
    return false;
  }
  if (c.active || working) {
    return true;
  }
  const ref = backgroundReferenceMs(c);
  return ref === 0 || now - ref < BACKGROUND_WINDOW_MS;
}

/**
 * groupConversations splits the list into Resident · Pinned (in pin order) and
 * then Needs you · Active · Today · Background · Earlier · Slack. Background
 * takes precedence over Pinned while background=true (the pin is preserved and
 * restored when moved out). A conversation that needs attention and is not
 * running goes to Needs you, except the selected one, which keeps its place so
 * it never jumps under the pointer. One whose subagents or shells still run
 * (working) is Active unless it needs the owner. A due reminder stays in Needs you until the
 * owner answers it: selected, running, pinned or in Background alike. Only the
 * Resident keeps its place at the top, with the reminder on its row.
 */
export function groupConversations(profileId: string, list: Conversation[], selected: string | null, now = Date.now(), working: ReadonlySet<string> = new Set()): Group[] {
  const resident = list.filter((c) => c.resident);
  const pins = list.filter((c) => c.pinned && !c.resident && !c.background && !c.reminders?.length).sort((a, b) => a.pinned! - b.pinned!);
  const groups: Group[] = [
    { label: "Resident", rows: resident },
    { label: "Pinned", rows: pins },
    { label: "Needs you", rows: [] },
    { label: "Active", rows: [] },
    { label: "Today", rows: [] },
    { label: "Background", rows: [] },
    { label: "Earlier", rows: [] },
    { label: "Slack", rows: [] },
  ];
  for (const c of list) {
    if (c.resident || pins.includes(c)) {
      continue;
    }
    if (c.reminders?.length) {
      groups[2].rows.push(c);
      continue;
    }
    if (c.background) {
      groups[inBackgroundSection(c, now, working.has(c.id)) ? 5 : 6].rows.push(c);
      continue;
    }
    const g = c.active ? 3 : c.id !== selected && attention(profileId, c.id) ? 2 : working.has(c.id) ? 3 : c.origin === "slack" ? 7 : sameLocalDay(c.last_activity_at, now) ? 4 : 6;
    groups[g].rows.push(c);
  }
  return groups.filter((g) => g.rows.length > 0);
}

/** pinnable: a root conversation of the list; the Resident is always first, imported history and subagents are not in the list. */
export const pinnable = (c: Conversation) => !c.resident && !isArchive(c.id) && c.origin !== "child";

/** listBlock is why the list cannot be changed now, "" when it can. */
function listBlock(): string {
  const p = profiles.value.find((x) => x.id === activeProfileId.value);
  return mutationBlock.value || (p && stateOf(p) !== "running" ? `${p.name} is ${stateOf(p)}.` : "");
}

/** changeRow sends a change of one conversation's place in the list and rereads the list; it announces the outcome. */
async function changeRow(store: ProfileStore, send: () => Promise<Receipt>, done: string, failed: string): Promise<void> {
  try {
    const receipt = await send();
    if (receipt.status === "rejected") {
      announce(receipt.detail || failed);
      return;
    }
    announce(done);
    await refreshList(store);
  } catch (err) {
    if (!bridge.isStale(err)) {
      announce((err as { message?: string })?.message || failed);
    }
  }
}

const canPin = () => (info.value?.capabilities ?? []).includes("conversation.pin");

export async function togglePinned(store: ProfileStore, c: Conversation): Promise<void> {
  const block = canPin() ? listBlock() : "Pins need a newer host.";
  if (block) {
    announce(block);
    return;
  }
  const next = !c.pinned;
  await changeRow(store, () => bridge.PinConversation(store.profileId, bridge.requestID(), c.id, next), `${next ? "Pinned" : "Unpinned"} ${conversationTitle(c)}`, "Could not change the pin");
}

export function pinItems(store: ProfileStore, c: Conversation): MenuItem[] {
  if (!pinnable(c) || !canPin()) {
    return [];
  }
  return [{ id: "pin", icon: "pin", label: c.pinned ? "Unpin" : "Pin", hint: phone.value ? undefined : "⇧⌘P", disabled: !!listBlock(), onSelect: () => void togglePinned(store, c) }];
}

export async function toggleBackground(store: ProfileStore, c: Conversation): Promise<void> {
  if (!pinnable(c) || listBlock()) {
    return;
  }
  const next = !c.background;
  const done = `${next ? "Moved" : "Moved out of Background:"} ${conversationTitle(c)}${next ? " to Background" : ""}`;
  await changeRow(store, () => bridge.SetConversationBackground(store.profileId, bridge.requestID(), c.id, next), done, "Could not update Background setting");
}

export function backgroundItems(store: ProfileStore, c: Conversation): MenuItem[] {
  if (!pinnable(c) || !(info.value?.capabilities ?? []).includes("conversation.background")) {
    return [];
  }
  return [
    {
      id: "background",
      icon: "layers",
      label: c.background ? "Move out of Background" : "Move to Background",
      disabled: !!listBlock(),
      onSelect: () => void toggleBackground(store, c),
    },
  ];
}

/** The lead dot: running, an unseen failure, anything else that needs the owner, subagents or shells still running, or the neutral dot. */
function leadTone(c: Conversation, kind: AttentionKind | null, working = false): string {
  return c.active ? "run" : kind === "failed" ? "err" : kind ? "new" : working ? "run" : "";
}

function ConversationRow({ store, conversation, working }: { store: ProfileStore; conversation: Conversation; working: boolean }) {
  const selected = store.selected.value === conversation.id;
  // On Now and Memory the nav item is the selection; the row keeps only its tab stop.
  const shown = selected && section.value === "conversations";
  const kind = attention(store.profileId, conversation.id);
  const title = conversationTitle(conversation);
  const reminder = reminderLine(conversation);
  const tone = leadTone(conversation, kind, working);
  const [menu, setMenu] = useState(false);
  const more = useRef<HTMLSpanElement>(null);
  const items: MenuItem[] = [
    {
      id: "details",
      icon: "info",
      label: "Conversation details",
      hint: phone.value ? undefined : "⌘I",
      onSelect: () => {
        selectConversation(conversation.id);
        openPanel({ kind: "details", conversationId: conversation.id });
      },
    },
    ...pinItems(store, conversation),
    ...backgroundItems(store, conversation),
    ...renameItems(store, conversation),
    ...(conversation.cwd ? [{ id: "cwd", icon: "folder" as const, label: "Copy working directory", onSelect: () => void navigator.clipboard?.writeText(conversation.cwd!) }] : []),
    { id: "id", icon: "copy", label: "Copy id", onSelect: () => void navigator.clipboard?.writeText(conversation.id) },
  ];
  const button = (
    <button
      type="button"
      class="conv-row"
      role="option"
      aria-selected={selected}
      aria-current={selected ? "true" : undefined}
      aria-label={kind ? `${title} · ${kind === "failed" && failureOf(conversation) === "job" ? "Failed job" : attentionLabels[kind]}${kind === "reminder" ? `: ${reminder}` : ""}` : undefined}
      tabIndex={selected ? 0 : -1}
      data-item
      data-id={conversation.id}
      onClick={() => {
        // From Needs you the page opens at the first unseen word row (spec §5.4 decision 6).
        const from = readFrom(store.profileId, conversation);
        if (from && !selected) {
          reading(readingKey(store.profileId, conversation.id)).startAt(from);
        }
        selectConversation(conversation.id);
      }}
      onContextMenu={(e) => {
        e.preventDefault();
        setMenu(true);
      }}
    >
      <span class="lead">
        {conversation.resident ? (
          <>
            <Mark state={conversation.active || working ? "running" : "idle"} />
            {kind && <span class={`dot ${tone}`} aria-hidden="true" />}
          </>
        ) : (
          <span class={tone ? `dot ${tone}` : "dot"} aria-hidden="true" />
        )}
      </span>
      {reminder ? (
        <span class="lbl conv-remind">
          <span class="t1">{title}</span>
          <small class="t1">{reminder}</small>
        </span>
      ) : (
        <span class="lbl t1">{title}</span>
      )}
    </button>
  );
  return (
    <div class={`conv${shown ? " sel" : ""}${kind ? " unread" : ""}${conversation.resident ? " resident" : ""}${reminder ? " due" : ""}`}>
      {title.length > 28 ? <Tooltip text={title} side="right">{button}</Tooltip> : button}
      <span class="conv-trail" ref={more}>
        <span class="conv-time num">{relative(conversation.last_activity_at)}</span>
        <IconButton icon="more" label="Conversation actions" dense class="conv-more" tabIndex={-1} onClick={() => setMenu(true)} />
      </span>
      {menu && <Menu label="Conversation actions" items={items} anchor={more.current} onClose={() => setMenu(false)} />}
    </div>
  );
}

/** Slack conversations are folded by default (spec §3.1). */
export const slackOpen = signal(false);

export function ConversationList({ store }: { store: ProfileStore }) {
  const [tick, setTick] = useState(0);
  const list = store.conversations.value;
  const now = Date.now();
  useEffect(() => {
    let nextExpiry = Infinity;
    for (const c of list) {
      if (!c.background || c.active) {
        continue;
      }
      const ref = backgroundReferenceMs(c);
      if (ref === 0) {
        continue;
      }
      const expiry = ref + BACKGROUND_WINDOW_MS;
      if (expiry > now && expiry < nextExpiry) {
        nextExpiry = expiry;
      }
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    if (Number.isFinite(nextExpiry)) {
      const delay = Math.max(0, Math.min(nextExpiry - Date.now(), 2_147_483_647));
      timer = setTimeout(() => setTick((t) => t + 1), delay);
    }
    const onVisible = () => {
      if (document.visibilityState === "visible") {
        setTick((t) => t + 1);
      }
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      if (timer !== undefined) {
        clearTimeout(timer);
      }
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [list, tick]);

  if (!listsLoaded.value.includes(listKey(store))) {
    return <div class="conv-list" aria-busy="true" aria-label="Loading conversations" />;
  }
  const working = workingIn(store);
  const groups = groupConversations(store.profileId, list, store.selected.value, now, working);
  const bgOpen = prefs.value.backgroundOpen;
  return (
    <List label="Conversations" class="conv-list">
      {groups.map((g) => {
        const slack = g.label === "Slack";
        const background = g.label === "Background";
        const activeCount = background ? g.rows.filter((c) => c.active || working.has(c.id)).length : 0;
        const expanded = slack ? slackOpen.value : background ? bgOpen : true;
        return (
          <div class="conv-group" key={g.label} role="group" aria-label={g.label}>
            {slack ? (
              <button type="button" class="sect fold" aria-expanded={slackOpen.value} onClick={() => (slackOpen.value = !slackOpen.value)}>
                <Icon name={slackOpen.value ? "chevronDown" : "chevronRight"} size={12} />
                <span class="t1">Slack</span>
                <Count n={g.rows.length} />
              </button>
            ) : background ? (
              <button type="button" class="sect fold" aria-expanded={bgOpen} onClick={() => setPref("backgroundOpen", !bgOpen)}>
                <Icon name={bgOpen ? "chevronDown" : "chevronRight"} size={12} />
                <span class="t1">Background</span>
                {activeCount > 0 && <span class="sect-meta num">{activeCount} active</span>}
              </button>
            ) : (
              g.label !== "Resident" && <div class="sect">{g.label}</div>
            )}
            {expanded && g.rows.map((c) => <ConversationRow key={c.id} store={store} conversation={c} working={working.has(c.id)} />)}
          </div>
        );
      })}
    </List>
  );
}

function ArchiveRow({ store, conversation, tabStop }: { store: ProfileStore; conversation: Conversation; tabStop: boolean }) {
  const selected = store.selected.value === conversation.id;
  const title = conversationTitle(conversation);
  const button = (
    <button
      type="button"
      class="conv-row"
      role="option"
      aria-selected={selected}
      aria-current={selected ? "true" : undefined}
      tabIndex={tabStop ? 0 : -1}
      data-item
      data-id={conversation.id}
      onClick={() => showArchive(store, conversation)}
    >
      <span class="lead">
        <span class="dot" aria-hidden="true" />
      </span>
      <span class="lbl t1">{title}</span>
    </button>
  );
  return (
    <div class={`conv${selected && section.value === "conversations" ? " sel" : ""}`}>
      {title.length > 28 ? <Tooltip text={title} side="right">{button}</Tooltip> : button}
      <span class="conv-trail">
        <span class="conv-time num">{fullDate(conversation.last_activity_at)}</span>
      </span>
    </div>
  );
}

/** Imported history: read-only conversations from another agent, folded by default, loaded once per profile and paged on demand. */
export function ArchiveSection({ store }: { store: ProfileStore }) {
  const supported = (info.value?.capabilities ?? []).includes("conversations.archive");
  useEffect(() => {
    if (supported && !store.archives.peek().loaded) {
      void loadArchives(store);
    }
  }, [store, supported]);
  const { rows, next, loading } = store.archives.value;
  if (!rows.length) {
    return null;
  }
  const open = archivesOpen.value;
  const tabStop = rows.find((c) => c.id === store.selected.value) ?? rows[0];
  return (
    <div class="conv-group archive-group" role="group" aria-label="Imported history">
      <button type="button" class="sect fold" aria-expanded={open} onClick={() => (archivesOpen.value = !open)}>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={12} />
        <span class="t1">Imported history</span>
      </button>
      {open && (
        <List label="Imported history" class="conv-list archive-list">
          {rows.map((c) => (
            <ArchiveRow key={c.id} store={store} conversation={c} tabStop={c === tabStop} />
          ))}
        </List>
      )}
      {open && next && (
        <Button variant="ghost" size="sm" class="archive-more" disabled={loading} onClick={() => void loadArchives(store)}>
          {loading ? "Loading…" : "Show more"}
        </Button>
      )}
    </div>
  );
}

export function Sidebar() {
  const store = activeStore.value;
  const block = mutationBlock.value;
  const Resources = slots.resources;
  return (
    <>
      <div class="bar sb-bar">
        <button type="button" class="quick-search" aria-label="Search" onClick={() => openPalette("all")}>
          <Icon name="search" size={14} /><span>Search</span><kbd>⌘K</kbd>
        </button>
        <IconButton icon="compose" label={block || "New conversation"} shortcut={block ? undefined : "⌘N"} disabled={!!block} onClick={() => (createOpen.value = true)} />
      </div>
      <AgentTile />
      <Nav />
      <ProfileNotice />
      <div class="sb-list">
        <ConversationList store={store} />
        {listsLoaded.value.includes(listKey(store)) && <ArchiveSection key={listKey(store)} store={store} />}
      </div>
      {Resources && (
        <div class="sb-foot">
          <Resources />
        </div>
      )}
    </>
  );
}
