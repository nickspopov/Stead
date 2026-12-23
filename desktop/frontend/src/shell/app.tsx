// The window shell (spec §4.3): grid of sidebar · main · [side panel when docked].
// The side panel overlays main below 1240 px. Every pane keeps its DOM across
// reconnects and refreshes; sheets and overlays sit above the grid.
import "../ui/tokens.css";
import "../ui/base.css";
import "../ui/shell.css";
import { effect } from "@preact/signals";
import { render } from "preact";
import { onUpdate } from "../bridge/events";
import { closePanel, panelStack } from "../panel/state";
import { applyPrefs, prefs } from "../state/prefs";
import { reportSeen } from "../state/attention";
import { activeStore } from "../state/profile";
import { isArchive, loadHome, onEnvelope, showOutcomes, shownConversation } from "./data";
import { Detail } from "./detail";
import { installKeys } from "./keys";
import { NoticeBar } from "./notice";
import { installPhoneHistory } from "./phone";
import { Resizer } from "./resizer";
import { AgentSheet, CreateSheet, SettingsSheet } from "./sheets";
import { RenameSheet } from "./rename";
import { Sidebar } from "./sidebar";
import { slots } from "./slots";
import { agentOpen, announcement, createOpen, panelMode, phone, renameTarget, section, settingsOpen, sidebarWidth, startOpen, watchAttentive, windowWidth } from "./state";

export function App() {
  const onPhone = phone.value;
  const collapsed = prefs.value.sidebarCollapsed && !onPhone;
  const shown = section.value === "conversations" ? shownConversation(activeStore.value) : undefined;
  const mode = shown && !isArchive(shown.id) ? panelMode.value : "closed";
  const Panel = slots.panel;
  // On a phone one screen shows: the list (sidebar) or the detail (main).
  const screen = onPhone ? (section.value === "conversations" && !shown && !startOpen.value ? "list" : "detail") : undefined;
  return (
    <div class="shell" data-sidebar={collapsed ? "hidden" : "docked"} data-panel={mode} data-phone={screen} style={{ "--sidebar-w": `${sidebarWidth.value}px` }}>
      {!collapsed && (
        <aside class="sidebar" aria-label="Sidebar">
          <Sidebar />
          <Resizer pref="sidebarWidth" direction={1} label="Resize sidebar" />
        </aside>
      )}
      <div class="main-col detail">
        <Detail />
        {mode === "overlay" && Panel && (
          <>
            <div class="scrim" onClick={closePanel} />
            <div class="panel-overlay">
              <Panel overlay />
            </div>
          </>
        )}
      </div>
      {mode === "docked" && Panel && (
        <div class="panel-col">
          <Resizer pref="panelWidth" direction={-1} label="Resize side panel" />
          <Panel overlay={false} />
        </div>
      )}
      <div class="sr-only" aria-live="polite" role="status">
        {announcement.value}
      </div>
      {settingsOpen.value && <SettingsSheet />}
      {agentOpen.value && <AgentSheet />}
      {createOpen.value && <CreateSheet />}
      {renameTarget.value && <RenameSheet key={renameTarget.value.conversationId} />}
      {slots.overlays.map((Overlay, i) => (
        <Overlay key={i} />
      ))}
      <NoticeBar />
    </div>
  );
}

/** A panel open on one conversation closes when another conversation, or an archive, is shown. */
function installPanelScope(): () => void {
  return effect(() => {
    const id = shownConversation(activeStore.value)?.id;
    const top = panelStack.peek().at(-1);
    if (top && (top.conversationId !== id || isArchive(id))) {
      closePanel();
    }
  });
}

/** start mounts the shell and subscribes to updates; returns the disposer. */
export function start(root: HTMLElement): () => void {
  const unsubscribe = onUpdate(onEnvelope);
  const disposePrefs = applyPrefs();
  const disposeScope = installPanelScope();
  const disposeSeen = [watchAttentive(), showOutcomes(), reportSeen()];
  const resize = () => (windowWidth.value = window.innerWidth);
  window.addEventListener("resize", resize);
  const removeKeys = installKeys();
  const removeHistory = installPhoneHistory();
  // Overlays outside the shell (palette, lightbox) read the phone layout from the root element.
  const disposePhone = effect(() => {
    document.documentElement.toggleAttribute("data-phone", phone.value);
  });
  render(<App />, root);
  void loadHome();
  return () => {
    unsubscribe();
    disposePrefs();
    disposeScope();
    disposeSeen.forEach((dispose) => dispose());
    window.removeEventListener("resize", resize);
    removeKeys();
    removeHistory();
    disposePhone();
    render(null, root);
  };
}
