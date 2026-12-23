// Shell state: section, layout modes, sheets, connection, per-profile running
// conversations and the live region. Data stores stay in state/profile.ts.

import { computed, signal } from "@preact/signals";
import { generation } from "../bridge/events";
import type { Conversation, Envelope } from "../bridge/types";
import { panelStack } from "../panel/state";
import { prefs } from "../state/prefs";
import { activeProfileId, connection, home, profileStore } from "../state/profile";
import type { IconName } from "../ui/icons";
import { conversationTitle, invalidateList } from "./data";

/** The destinations under the agent tile (spec §2), in ⌘1–⌘4 order. */
export const sections = [
  { id: "conversations", label: "Conversations", icon: "message" },
  { id: "now", label: "Now", icon: "activity" },
  { id: "memory", label: "Memory", icon: "book" },
  { id: "board", label: "Board", icon: "layers" },
] as const satisfies readonly { id: string; label: string; icon: IconName }[];

export type Section = (typeof sections)[number]["id"];

export const section = signal<Section>("conversations");
export const settingsOpen = signal(false);
export const createOpen = signal(false);
/** On a phone the start screen (src/start) lies over the list; elsewhere it shows whenever no conversation is selected. */
export const startOpen = signal(false);
/** The conversation the Rename sheet is open on (shell/rename.tsx). */
export const renameTarget = signal<{ profileId: string; conversationId: string } | null>(null);
/** The Imported history section of the sidebar is unfolded. */
export const archivesOpen = signal(false);
/** The Agent sheet (⌘,, spec §3.5); its body is slots.sections.agent. */
export const agentOpen = signal(false);

/** From this width the side panel docks; below it opens as an overlay over main (spec §4.3). */
export const panelDockWidth = 1240;
/** A docked panel never leaves main narrower than this; wider sidebar or panel widths switch it to the overlay. */
export const mainMinWidth = 632;
/** Below this width the sidebar narrows to 216 px. */
export const narrowWidth = 1000;
const narrowSidebar = 216;

export const windowWidth = signal(typeof window === "undefined" ? 1440 : window.innerWidth);

/** Below this width (the web page on a phone) the shell shows one screen at a time; the desktop window is never this narrow. */
export const phoneWidth = 760;
export const phone = computed(() => windowWidth.value < phoneWidth);

/**
 * A touch screen types with a soft keyboard: Return inserts a newline, the Send button sends.
 * A narrow window with a mouse and a hardware keyboard keeps Enter = send.
 */
export const softKeys = signal(typeof matchMedia === "function" && matchMedia("(hover: none) and (pointer: coarse)").matches);

/**
 * attentive: the owner can be looking at this page. What another device shows as
 * read depends on it, so a page left open behind other windows does not count. On
 * a touch screen a visible page is in use; elsewhere it also needs the focus.
 */
const looking = () => document.visibilityState === "visible" && (softKeys.value || document.hasFocus());
export const attentive = signal(looking());

/** watchAttentive follows visibility and focus; using the page counts as focus. */
export function watchAttentive(): () => void {
  const off = new AbortController();
  const update = () => (attentive.value = looking());
  const used = () => (attentive.value = true);
  document.addEventListener("visibilitychange", update, { signal: off.signal });
  for (const kind of ["focus", "blur"]) window.addEventListener(kind, update, { signal: off.signal });
  for (const kind of ["pointerdown", "keydown"]) window.addEventListener(kind, used, { signal: off.signal, capture: true });
  return () => off.abort();
}

export type PanelMode = "docked" | "overlay" | "closed";

export const sidebarWidth = computed(() => (windowWidth.value < narrowWidth ? narrowSidebar : prefs.value.sidebarWidth));

/** The side panel shows only on the Conversations page, and only while its stack is not empty. */
export const panelMode = computed<PanelMode>(() => {
  if (section.value !== "conversations" || panelStack.value.length === 0) {
    return "closed";
  }
  const p = prefs.value;
  const main = windowWidth.value - (p.sidebarCollapsed ? 0 : sidebarWidth.value) - p.panelWidth;
  return windowWidth.value >= panelDockWidth && main >= mainMinWidth ? "docked" : "overlay";
});

/** pageVisible: the owner can be looking at the page of the conversation; a side panel that is not docked covers it. */
export const pageVisible = computed(() => attentive.value && panelMode.value !== "overlay");

/** Why commands are disabled right now, or "" when they may run. */
export const mutationBlock = computed(() => {
  if (!home.value?.home || home.value.error) {
    return "No agent home is connected.";
  }
  if (connection.value !== "connected") {
    return "Reconnecting to the daemon; commands are paused.";
  }
  return "";
});

/** Running conversation ids per profile, from conversation lists and run events. */
export const running = signal<Record<string, string[]>>({});

/** The live region text: admission results, errors and terminal run status. */
export const announcement = signal("");
let announcementTimer: ReturnType<typeof setTimeout> | undefined;

export function announce(text: string): void {
  announcement.value = text;
  clearTimeout(announcementTimer);
  announcementTimer = setTimeout(() => (announcement.value = ""), 5000);
}

/** The conversation whose page is mounted, a subagent's included; the selection alone may not be on screen. */
export const onScreen = signal<{ profileId: string; conversationId: string } | null>(null);

/** seedRunning takes what runs from a list; for a live conversation the events since are newer. */
export function seedRunning(profileId: string, conversations: Conversation[], live: (id: string) => boolean = () => false): void {
  const now = running.value[profileId] ?? [];
  running.value = { ...running.value, [profileId]: conversations.filter((c) => (live(c.id) ? now.includes(c.id) : c.active)).map((c) => c.id) };
}

function setRunning(profileId: string, conversationId: string, on: boolean): void {
  const ids = (running.value[profileId] ?? []).filter((id) => id !== conversationId);
  running.value = { ...running.value, [profileId]: on ? [...ids, conversationId] : ids };
}

/**
 * handleEnvelope feeds the shell from the update stream: staleness and activity
 * for every profile. Only the active profile is announced; an
 * inactive one shows a dot in the profile menu and nothing else.
 */
export function handleEnvelope(envelope: Envelope): void {
  if (envelope.generation !== generation.value) {
    return;
  }
  if (envelope.state) {
    connection.value = envelope.state;
  }
  const event = envelope.event;
  if (!event?.profile_id) {
    return;
  }
  const profileId = event.profile_id;
  const inv = event.kind === "snapshot.invalidate" ? (event.payload as { reason?: string; sections?: string[] } | undefined) : undefined;
  if (
    event.kind === "run.started" ||
    event.kind === "run.finished" ||
    event.kind === "resident.reply" ||
    event.kind === "job.occurred" ||
    (inv && (inv.reason === "background_enabled" || !inv.sections?.length || inv.sections.includes("conversations")))
  ) {
    invalidateList(profileStore(profileId), event.conversation_id);
  }
  if (!event.conversation_id) {
    return;
  }
  if (event.kind === "run.started") {
    setRunning(profileId, event.conversation_id, true);
  } else if (event.kind === "run.finished") {
    setRunning(profileId, event.conversation_id, false);
    if (profileId === activeProfileId.value) {
      const status = String((event.payload as { status?: string } | undefined)?.status ?? "finished");
      const c = profileStore(profileId).conversations.value.find((x) => x.id === event.conversation_id);
      const title = c ? conversationTitle(c, profileId) : "Conversation";
      announce(`${title}: run ${status}`);
    }
  }
}
