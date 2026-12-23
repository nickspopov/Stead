// Main column: the conversation page, the Now and Memory pages, and the
// empty states (spec §3.7): the start screen (src/start), no home / daemon not running.
import type { ComponentChildren } from "preact";
import type { HomeState } from "../bridge/types";
import { useEffect } from "preact/hooks";
import { ConversationPane } from "../conversation/pane";
import { prefs } from "../state/prefs";
import { activeStore, home } from "../state/profile";
import { Button, IconButton } from "../ui/Button";
import { EmptyState } from "../ui/EmptyState";
import { attachHome, chooseHome, knownHomes, listKey, listsLoaded, loadHome, loadKnownHomes, shownConversation } from "./data";
import { toggleSidebar } from "./keys";
import { Start } from "../start";
import { PhoneBack } from "./phone";
import { slots } from "./slots";
import { announce, section, sections } from "./state";

/** A page without a conversation: the bar (drag region, sidebar button, title) over a body. */
function Page({ title, children }: { title?: string; children: ComponentChildren }) {
  return (
    <section class="main page-main" aria-label={title}>
      <header class="bar main-bar">
        <PhoneBack />
        {prefs.value.sidebarCollapsed && <IconButton icon="panelLeft" label="Show sidebar" shortcut="⌘⌥S" class="sb-show" onClick={toggleSidebar} />}
        {title && <span class="ctitle t1">{title}</span>}
      </header>
      <div class="page-body">{children}</div>
    </section>
  );
}

/** startCommand starts the service of the attached root or home; the path is shell-quoted. */
const startCommand = (state: HomeState) => `stead-service start ${state.root ? "--root" : "--home"} '${state.home.replaceAll("'", `'\\''`)}'`;

/** KnownHomes: one click attaches a root or home found on this machine; the folder dialog is the fallback. */
function KnownHomes() {
  useEffect(() => void loadKnownHomes(), []);
  const others = knownHomes.value.filter((k) => k.path !== home.value?.home);
  return (
    <div class="known-homes">
      {others.map((k) => (
        <Button key={k.path} class="known-home" onClick={() => void attachHome(k.path)}>
          <span class="mono">{k.path}</span>
          <span class="muted">
            {k.root ? "Stead root" : "agent home"}
            {k.remembered ? " · last used" : ""}
          </span>
        </Button>
      ))}
      <Button variant="ghost" onClick={() => void chooseHome()}>
        Choose folder…
      </Button>
      <p class="t-caption muted">In the folder dialog, press ⌘⇧. to show hidden folders.</p>
    </div>
  );
}

function NoHome() {
  const state = home.value;
  if (!state?.home) {
    return (
      <Page>
        <EmptyState state="offline" title="Choose Stead's home" line="The window connects to a running Stead daemon; it never starts one." />
        <KnownHomes />
      </Page>
    );
  }
  return (
    <Page>
      <EmptyState
        state="offline"
        title="Stead's daemon is not running."
        line={`Start it with ${startCommand(state)}, then Reconnect.`}
        primary={{ label: "Reconnect", onClick: () => void loadHome() }}
        suggestions={[{ label: "Copy command", onClick: () => void navigator.clipboard?.writeText(startCommand(state)).then(() => announce("Command copied")) }]}
      />
      <KnownHomes />
    </Page>
  );
}

export function Detail() {
  const state = home.value;
  if (state && (!state.home || state.error)) {
    return <NoHome />;
  }
  const store = activeStore.value;
  const current = section.value;
  if (current === "now" || current === "memory" || current === "board") {
    const View = slots.sections[current];
    const label = sections.find((s) => s.id === current)!.label;
    return <Page title={label}>{View && <View store={store} />}</Page>;
  }
  const conversation = shownConversation(store);
  if (conversation) {
    return <ConversationPane key={`${store.profileId}/${conversation.id}`} store={store} conversation={conversation} />;
  }
  return <Page>{listsLoaded.value.includes(listKey(store)) && <Start key={`${store.generation}/${store.profileId}`} store={store} />}</Page>;
}
