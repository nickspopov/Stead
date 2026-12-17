// Main column: the conversation page, the Now and Memory pages, and the
// empty states (spec §3.7): rest, first run, no home / daemon not running.
import type { ComponentChildren } from "preact";
import type { HomeState } from "../bridge/types";
import { useEffect } from "preact/hooks";
import { ConversationPane } from "../conversation/pane";
import { attention } from "../state/attention";
import { prefs } from "../state/prefs";
import { activeProfileId, activeStore, connection, home, profiles, type ProfileStore } from "../state/profile";
import { Button, IconButton } from "../ui/Button";
import { EmptyState } from "../ui/EmptyState";
import { attachHome, chooseHome, conversationTitle, info, knownHomes, listKey, listsLoaded, loadHome, loadKnownHomes, runningTitles, selectConversation, shownConversation } from "./data";
import { toggleSidebar } from "./keys";
import { openResident } from "../resident/open";
import { PhoneBack } from "./phone";
import { slots } from "./slots";
import { announce, createOpen, section, sections } from "./state";
import { stateSentence } from "./tile";
import { hhmm } from "./time";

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

const clip = (s: string) => (s.length > 32 ? `${s.slice(0, 31)}…` : s);

/** Rest state (no conversation selected) and first run (no conversations). */
function Rest({ store }: { store: ProfileStore }) {
  const list = store.conversations.value;
  const name = profiles.value.find((p) => p.id === activeProfileId.value)?.name ?? "Stead";
  const recent = list.filter((c) => c.origin !== "slack").sort((a, b) => (b.last_activity_at ?? "").localeCompare(a.last_activity_at ?? ""))[0];
  if (!list.length) {
    return (
      <div class="rest">
        <EmptyState title="What should we work on?" line={`Start a conversation with ${name} for a specific task or project.`}
          primary={{ label: "New conversation", shortcut: "⌘N", onClick: () => (createOpen.value = true) }} />
        {info.value?.capabilities?.includes("resident.manage") && (
          <div class="resident-invite">
            <h3>One conversation to come back to</h3>
            <p>Resident keeps one ongoing conversation with {name} across days and projects. You decide when to turn it on.</p>
            <Button onClick={() => void openResident()}>Explore Resident</Button>
          </div>
        )}
      </div>
    );
  }
  const titles = runningTitles(store);
  const needYou = list.filter((c) => attention(store.profileId, c.id)).length;
  const s = stateSentence({ online: connection.value === "connected", running: titles, subagents: slots.counts.subagents?.() ?? 0, needYou: 0 });
  const last = list.reduce((t, c) => Math.max(t, Date.parse(c.last_activity_at ?? "") || 0), 0);
  const parts = [s.word === "Idle" && last ? `Idle since ${hhmm(last)}` : s.word + s.rest];
  if (info.value?.memory_revision) {
    parts.push(`memory ${info.value.memory_revision.slice(0, 7)}`);
  }
  if (needYou) {
    parts.push(`${needYou} ${needYou === 1 ? "conversation needs" : "conversations need"} you`);
  }
  return (
    <div class="rest">
      <EmptyState
        title={name}
        state={titles.length ? "running" : "idle"}
        line={parts.join(" · ")}
        primary={recent ? { label: `Continue "${clip(conversationTitle(recent))}"`, onClick: () => selectConversation(recent.id) } : undefined}
        suggestions={[{ label: "New conversation", shortcut: "⌘N", onClick: () => (createOpen.value = true) }]}
      />
    </div>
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
  return <Page>{listsLoaded.value.includes(listKey(store)) && <Rest store={store} />}</Page>;
}
