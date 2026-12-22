// The scoped keyboard map (spec §9 #16). One window listener, installed by the
// shell, owns every global shortcut; keys are matched by physical code so they
// work in any layout (Option changes e.key on macOS). Editing keys inside the
// composer (⌘↑/⌘↓, ⌥←/→, ⌘A, undo) are never bound and stay native.

import { dispatch } from "../commands/dispatcher";
import { openPalette, palette, closePalette } from "../palette/state";
import { closePanel, lastPanel, openPanel, panelStack } from "../panel/state";
import { prefs, setPref } from "../state/prefs";
import { activeProfileId, activeStore, profiles } from "../state/profile";
import { toggleResidentView } from "../transcript/resident-mode";
import { voice } from "../voice/controller";
import { previousProfile } from "./agents";
import { info, isArchive, previousConversation, selectConversation, selectedRoot, shownConversation, switchProfile } from "./data";
import { groupConversations, pinnable, togglePinned } from "./sidebar";
import { workingIn } from "./slots";
import { agentOpen, announce, createOpen, mutationBlock, section, sections } from "./state";

/** togglePanel closes the side panel, or opens it on the conversation's last object, else its details. An archive has no panel. */
export function togglePanel(): void {
  if (panelStack.value.length) {
    closePanel();
    return;
  }
  const id = shownConversation(activeStore.value)?.id;
  if (id && !isArchive(id)) {
    section.value = "conversations";
    openPanel(lastPanel(id) ?? { kind: "details", conversationId: id });
  }
}

export function toggleSidebar(): void {
  setPref("sidebarCollapsed", !prefs.value.sidebarCollapsed);
}

/** commandContext is what a shortcut or palette command acts on: the active profile and its selected conversation. */
export function commandContext() {
  const store = activeStore.value;
  return { profileId: store.profileId, conversationId: store.selected.value ?? undefined };
}

/** openModelPicker runs the `model` command for the selected conversation; read-only ones have no picker. */
export function openModelPicker(): boolean {
  const conversation = selectedRoot(activeStore.value);
  if (!conversation?.writable) {
    announce(conversation ? "This conversation is read-only; its model cannot be changed here." : "Open a conversation to change its model.");
    return false;
  }
  section.value = "conversations";
  return dispatch("model", "", commandContext(), info.value?.capabilities ?? []);
}

function stop(): void {
  const id = activeStore.value.selected.value;
  if (!id || isArchive(id)) {
    return;
  }
  section.value = "conversations";
  if (!mutationBlock.value) {
    dispatch("stop", "", commandContext(), info.value?.capabilities ?? []);
  }
}

export function focusComposer(): void {
  section.value = "conversations";
  document.querySelector<HTMLTextAreaElement>(".composer textarea")?.focus();
}

function stepConversation(delta: 1 | -1): void {
  const store = activeStore.value;
  const order = groupConversations(store.profileId, store.conversations.value, store.selected.value, Date.now(), workingIn(store)).flatMap((g) => g.rows);
  if (order.length === 0) {
    return;
  }
  const at = order.findIndex((c) => c.id === store.selected.value);
  const next = at < 0 ? (delta > 0 ? 0 : order.length - 1) : Math.min(Math.max(at + delta, 0), order.length - 1);
  selectConversation(order[next].id);
}

function recentSwitch(): void {
  const id = previousConversation();
  if (id) {
    selectConversation(id);
  }
}

/** switchAgent is the agent switch of the shortcuts: a live voice call would end, so they leave it alone (D3). */
function switchAgent(id: string | undefined): void {
  if (!id || id === activeProfileId.value) {
    return;
  }
  if (voice.value) {
    announce("End the voice call to switch agents; switching from the agent menu ends the call.");
    return;
  }
  switchProfile(id);
}

export function switchToPrevious(): void {
  switchAgent(previousProfile()?.id);
}

/** showResident selects the active agent's Resident; it never opens the Resident sheet (D4). */
export function showResident(): void {
  const resident = activeStore.value.conversations.value.find((c) => c.resident);
  if (resident) {
    selectConversation(resident.id);
  } else {
    announce(`No Resident for ${profiles.value.find((p) => p.id === activeProfileId.value)?.name ?? "this agent"}`);
  }
}

/** pinSelected pins or unpins the selected root conversation; the Resident stays first (D5). */
export function pinSelected(): void {
  const store = activeStore.value;
  const conversation = selectedRoot(store);
  if (!conversation || store.childPath.value.length || isArchive(conversation.id)) {
    return;
  }
  if (pinnable(conversation)) {
    void togglePinned(store, conversation);
  } else {
    announce("The Resident is always first");
  }
}

/** residentOnScreen is the Resident when its page is on screen (not one of its subagents). */
export function residentOnScreen() {
  const store = activeStore.value;
  const shown = shownConversation(store);
  return section.value === "conversations" && !store.childPath.value.length && shown?.resident ? shown : undefined;
}

/** switchResidentView toggles Chat / Activity while the Resident is on screen (D6). */
export function switchResidentView(): void {
  const resident = residentOnScreen();
  if (resident) {
    toggleResidentView(activeStore.value.profileId, resident.id);
  }
}

function globalAction(e: KeyboardEvent): (() => void) | null {
  if (e.ctrlKey && !e.metaKey && !e.altKey && e.code === "Tab") {
    return e.shiftKey ? switchToPrevious : recentSwitch;
  }
  if (!e.metaKey || e.ctrlKey) {
    return null;
  }
  const plain = !e.altKey && !e.shiftKey;
  const digit = /^Digit([0-9])$/.exec(e.code);
  if (digit && !e.shiftKey) {
    const n = Number(digit[1]);
    if (e.altKey) {
      const agent = n ? profiles.value[n - 1] : undefined;
      return agent ? () => switchAgent(agent.id) : null;
    }
    return n === 0 ? showResident : n <= sections.length ? () => (section.value = sections[n - 1].id) : null;
  }
  switch (true) {
    case e.code === "KeyK" && plain:
      return () => (palette.value ? closePalette() : openPalette("all"));
    case e.code === "KeyF" && plain:
      return () => openPalette("find");
    case e.code === "Comma" && plain:
      return () => (agentOpen.value = true);
    case e.code === "KeyN" && plain:
      return () => (createOpen.value = true);
    case e.code === "KeyL" && plain:
      return focusComposer;
    case e.code === "KeyI" && plain:
      return togglePanel;
    case e.code === "Period" && plain:
      return stop;
    case e.code === "KeyM" && e.shiftKey && !e.altKey:
      return openModelPicker;
    case e.code === "KeyP" && e.shiftKey && !e.altKey:
      return pinSelected;
    case e.code === "KeyA" && e.shiftKey && !e.altKey:
      return residentOnScreen() ? switchResidentView : null;
    case e.code === "KeyS" && e.altKey && !e.shiftKey:
      return toggleSidebar;
    case e.code === "ArrowUp" && e.altKey && !e.shiftKey:
      return () => stepConversation(-1);
    case e.code === "ArrowDown" && e.altKey && !e.shiftKey:
      return () => stepConversation(1);
  }
  return null;
}

/** expandRun opens every collapsed step of the focused step's run: all rail segments with its run id. */
function expandRun(from: HTMLElement): void {
  const rail = from.closest(".rg");
  const run = rail?.getAttribute("data-run");
  const rails = run ? document.querySelectorAll(`.rg[data-run="${CSS.escape(run)}"]`) : rail ? [rail] : [];
  for (const r of rails) {
    r.querySelectorAll<HTMLButtonElement>('.step-summary[aria-expanded="false"]').forEach((b) => b.click());
  }
}

/** Transcript row scope: →/← expand/collapse the focused step, ⌥→ expands every step of its run. */
function rowAction(e: KeyboardEvent): (() => void) | null {
  const target = e.target as HTMLElement | null;
  if (!target?.matches?.(".step-summary[aria-expanded]") || e.metaKey || e.ctrlKey || e.shiftKey) {
    return null;
  }
  const open = target.getAttribute("aria-expanded") === "true";
  if (e.code === "ArrowRight") {
    return e.altKey ? () => expandRun(target) : open ? null : () => target.click();
  }
  if (e.code === "ArrowLeft" && !e.altKey && open) {
    return () => target.click();
  }
  return null;
}

export function onKey(e: KeyboardEvent): void {
  if (e.defaultPrevented || e.isComposing) {
    return;
  }
  // An open modal dialog owns the keyboard: no global shortcut acts behind it (Esc closes it first),
  // except the palette's own ⌘K (close) and ⌘F (Find). Closing copies (src/ui/leave.ts) are inert and do not count.
  const modal = Array.from(document.querySelectorAll('[aria-modal="true"]')).find((m) => !m.closest("[inert]"));
  if (modal && !(modal.classList.contains("palette") && (e.code === "KeyK" || e.code === "KeyF") && e.metaKey && !e.altKey && !e.shiftKey && !e.ctrlKey)) {
    return;
  }
  const act = globalAction(e) ?? rowAction(e);
  if (act) {
    e.preventDefault();
    act();
  }
}

/** installKeys adds the window listener; returns its remover. */
export function installKeys(): () => void {
  window.addEventListener("keydown", onKey);
  return () => window.removeEventListener("keydown", onKey);
}
