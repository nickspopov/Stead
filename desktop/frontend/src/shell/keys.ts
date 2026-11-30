// The scoped keyboard map (spec §9 #16). One window listener, installed by the
// shell, owns every global shortcut; keys are matched by physical code so they
// work in any layout (Option changes e.key on macOS). Editing keys inside the
// composer (⌘↑/⌘↓, ⌥←/→, ⌘A, undo) are never bound and stay native.

import { dispatch } from "../commands/dispatcher";
import { openPalette, palette, closePalette } from "../palette/state";
import { closePanel, lastPanel, openPanel, panelStack } from "../panel/state";
import { prefs, setPref } from "../state/prefs";
import { activeStore } from "../state/profile";
import { info, previousConversation, selectConversation, shownConversation } from "./data";
import { groupConversations } from "./sidebar";
import { agentOpen, announce, createOpen, mutationBlock, section, sections } from "./state";

/** togglePanel closes the side panel, or opens it on the conversation's last object, else its details. */
export function togglePanel(): void {
  if (panelStack.value.length) {
    closePanel();
    return;
  }
  const id = shownConversation(activeStore.value)?.id;
  if (id) {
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

function selectedConversation() {
  const store = activeStore.value;
  return store.conversations.value.find((c) => c.id === store.selected.value);
}

/** openModelPicker runs the `model` command for the selected conversation; read-only ones have no picker. */
export function openModelPicker(): boolean {
  const conversation = selectedConversation();
  if (!conversation?.writable) {
    announce(conversation ? "This conversation is read-only; its model cannot be changed here." : "Open a conversation to change its model.");
    return false;
  }
  section.value = "conversations";
  return dispatch("model", "", commandContext(), info.value?.capabilities ?? []);
}

function stop(): void {
  if (!activeStore.value.selected.value) {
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
  const order = groupConversations(store.profileId, store.conversations.value, store.selected.value).flatMap((g) => g.rows);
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

function globalAction(e: KeyboardEvent): (() => void) | null {
  if (e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey && e.code === "Tab") {
    return recentSwitch;
  }
  if (!e.metaKey || e.ctrlKey) {
    return null;
  }
  const plain = !e.altKey && !e.shiftKey;
  const digit = /^Digit([1-4])$/.exec(e.code);
  if (digit && plain) {
    return () => (section.value = sections[Number(digit[1]) - 1].id);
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
  // A modal sheet owns the keyboard: no global shortcut (⌘K included) acts behind it; Esc closes it first.
  if (document.querySelector(".sheet")) {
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
