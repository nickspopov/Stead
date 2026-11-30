// Main column: the conversation page, the Now and Memory pages, and the
// empty states (spec §3.7): rest, first run, no home / daemon not running.
import type { ComponentChildren } from "preact";
import { ConversationPane } from "../conversation/pane";
import { attention } from "../state/attention";
import { prefs } from "../state/prefs";
import { activeProfileId, activeStore, connection, home, profiles, type ProfileStore } from "../state/profile";
import { IconButton } from "../ui/Button";
import { EmptyState } from "../ui/EmptyState";
import { chooseHome, conversationTitle, info, listKey, listsLoaded, loadHome, runningTitles, selectConversation, shownConversation } from "./data";
import { toggleSidebar } from "./keys";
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

const startCommand = "stead-service start";

function NoHome() {
  const state = home.value;
  if (!state?.home) {
    return (
      <Page>
        <EmptyState state="offline" title="Choose Stead's home" line="The window connects to a running Stead daemon; it never starts one." primary={{ label: "Choose home…", onClick: () => void chooseHome() }} />
      </Page>
    );
  }
  return (
    <Page>
      <EmptyState
        state="offline"
        title="Stead's daemon is not running."
        line={`Start it with ${startCommand}, then Reconnect.`}
        primary={{ label: "Reconnect", onClick: () => void loadHome() }}
        suggestions={[
          { label: "Copy command", onClick: () => void navigator.clipboard?.writeText(startCommand).then(() => announce("Command copied")) },
          { label: "Choose home…", onClick: () => void chooseHome() },
        ]}
      />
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
        <EmptyState title="What should we work on?" primary={{ label: "New conversation", shortcut: "⌘N", onClick: () => (createOpen.value = true) }} />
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
