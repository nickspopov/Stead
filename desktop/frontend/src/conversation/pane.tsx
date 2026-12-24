// The conversation page (spec §3.1, §4.3, §5.5). Structure, top to bottom, as
// the grid rows of .main: the 48 px bar, the one scroller and the dock.
//
//   section.main.conversation-pane
//     header.bar             compact title once the page header scrolled away · ··· · panel toggle
//     div.transcript-scroll  [data-scroll=transcript], the only scroller
//       div.measure          720 px reading column
//         header.page-h      date line · serif title · subtitle (path · model · thinking)
//         <slots.transcript> rows ([data-key] items)
//     div.dock               [data-probe=dock], a grid row (never an overlay); its ::before is the 24 px fade
//       button.latest-pill   [data-probe=latest-pill], only while READING (spec §5.4)
//       button.reminders-pill       only while a due reminder's card is off screen
//       div.measure.composer-slot   <slots.composer> or the read-only line
//
// Scroll following (transcript/reading.ts) observes the scroller and div.measure.
import { compactBlock } from "./compact";
import { Outline } from "./outline";
import { Fragment } from "preact";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { available, dispatch } from "../commands/dispatcher";
import type { Conversation } from "../bridge/types";
import { readBoard } from "../board/api";
import { boardTick, boardUnseen, openBoardPanel } from "../board/state";
import { closePanel, panelStack, openPanel } from "../panel/state";
import { openResidentBoard, openResidentSettings } from "../resident/open";
import { conversationTitle, info } from "../shell/data";
import { NativeTools } from "../picker/native-tools";
import { commandContext, openModelPicker, togglePanel, toggleSidebar } from "../shell/keys";
import { fullDate } from "../shell/time";
import { PhoneBack } from "../shell/phone";
import { renameItems, RenameTitle } from "../shell/rename";
import { backgroundItems, pinItems } from "../shell/sidebar";
import { HiddenReminders } from "../reminders";
import { slots } from "../shell/slots";
import { announce, onScreen, phone } from "../shell/state";
import { prefs } from "../state/prefs";
import type { ProfileStore } from "../state/profile";
import { IconButton } from "../ui/Button";
import { Chip } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Path } from "../ui/Path";
import { Menu, type MenuItem } from "../ui/Popover";
import { Tooltip } from "../ui/Tooltip";
import { closeReading, reading, readingKey, type Reading } from "../transcript/reading";

/** The user's home directory inside a macOS or Linux path, shown as "~". */
export function homeOf(path: string): string {
  return /^\/(?:Users|home)\/[^/]+/.exec(path)?.[0] ?? "";
}

export function dateLine(iso: string | undefined): string {
  return (iso ? new Date(iso) : new Date()).toLocaleDateString("en-US", { weekday: "long", month: "short", day: "numeric" });
}

/** The conversations above the one on screen: the selected root, then the open subagents before it. */
function ancestors(store: ProfileStore): { title: string; depth: number }[] {
  const path = store.childPath.value;
  if (!path.length) {
    return [];
  }
  const root = store.conversations.value.find((c) => c.id === store.selected.value);
  return [{ title: root ? conversationTitle(root) : "Parent", depth: 0 }, ...path.slice(0, -1).map((c, i) => ({ title: conversationTitle(c), depth: i + 1 }))];
}

function Origin({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  if (conversation.origin === "archive") return <span>Imported history</span>;
  const up = ancestors(store);
  if (!up.length) {
    return <span>{conversation.origin === "slack" ? "Slack" : "Local"}</span>;
  }
  return (
    <nav class="crumbs" aria-label="Subagent path">
      <span>Subagent of</span>
      {up.map((a, i) => (
        <Fragment key={a.depth}>
          {i > 0 && <Icon name="chevronRight" size={12} />}
          <Tooltip text={`Back to ${a.title}`}>
            <button type="button" class="crumb t1" onClick={() => (store.childPath.value = store.childPath.value.slice(0, a.depth))}>
              {a.title}
            </button>
          </Tooltip>
        </Fragment>
      ))}
    </nav>
  );
}

function PageHeader({ store, conversation, titleRef }: { store: ProfileStore; conversation: Conversation; titleRef: { current: HTMLHeadingElement | null } }) {
  const { model, thinking } = conversation.model;
  return (
    <header class="page-h">
      <div class="page-date">
        <span>{conversation.origin === "archive" && conversation.last_activity_at
          ? fullDate(conversation.last_activity_at)
          : dateLine(conversation.last_activity_at)}</span>
        <span class="sep">·</span>
        <Origin store={store} conversation={conversation} />
      </div>
      <h1 ref={titleRef}>
        <RenameTitle store={store} conversation={conversation} />
      </h1>
      <div class="subt">
        {conversation.cwd && (
          <span class="subt-path">
            <Icon name="folder" size={14} />
            <Path path={conversation.cwd} home={homeOf(conversation.cwd)} onCopied={() => announce("Working directory copied")} />
          </span>
        )}
        {model && (
          <>
            {conversation.cwd && <span class="sep">·</span>}
            {conversation.writable ? <Chip label={model} chevron={false} tip="Switch model ⇧⌘M" onClick={openModelPicker} /> : <span class="t1">{model}</span>}
          </>
        )}
        {thinking && (
          <>
            <span class="sep">·</span>
            <span>{thinking}</span>
          </>
        )}
      </div>
    </header>
  );
}

function ReadOnly({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const up = ancestors(store);
  const parent = up.at(-1);
  return (
    <p class="readonly">
      <span class="t1">Subagent of {parent?.title ?? "another conversation"}</span>
      {parent && (
        <>
          <span>·</span>
          <button type="button" class="btn ghost sm" onClick={() => (store.childPath.value = store.childPath.value.slice(0, parent.depth))}>
            Open parent
          </button>
        </>
      )}
      <NativeTools store={store} conversation={conversation} />
    </p>
  );
}

function ConversationMenu({ store, conversation, onClose, anchor }: { store: ProfileStore; conversation: Conversation; onClose: () => void; anchor: HTMLElement | null }) {
  const caps = info.value?.capabilities ?? [];
  const items: MenuItem[] = [
    { id: "details", icon: "info" as const, label: "Conversation details", hint: phone.value ? undefined : "⌘I", onSelect: () => openPanel({ kind: "details", conversationId: conversation.id }) },
    ...pinItems(store, conversation),
    ...backgroundItems(store, conversation),
    ...renameItems(store, conversation),
    { id: "context", icon: "brain" as const, label: "Context", onSelect: () => openPanel({ kind: "context", conversationId: conversation.id }) },
    { id: "board", icon: "layers" as const, label: "Board", onSelect: () => openBoardPanel(conversation.id) },
    ...(conversation.resident && caps.includes("resident.manage") ? [{ id: "resident-settings", icon: "sliders" as const, label: "Resident settings…", onSelect: openResidentSettings }] : []),
    ...(conversation.resident && caps.includes("resident.inspection") ? [{ id: "resident-board", icon: "home" as const, label: "Resident board", onSelect: () => openResidentBoard(store.profileId) }] : []),
    ...(conversation.cwd ? [{ id: "cwd", icon: "folder" as const, label: "Copy working directory", onSelect: () => void navigator.clipboard?.writeText(conversation.cwd!).then(() => announce("Working directory copied")) }] : []),
    ...(!compactBlock(conversation, store) && available("compact", caps) ? [{ id: "compact", icon: "layers" as const, label: "Compact now", onSelect: () => void dispatch("compact", "", commandContext(), caps) }] : []),
    { id: "id", icon: "copy" as const, label: "Copy id", onSelect: () => void navigator.clipboard?.writeText(conversation.id) },
  ];
  return <Menu label="Conversation" items={items} anchor={anchor} align="end" onClose={onClose} />;
}

/** BoardButton opens the conversation board in the side panel; a dot marks a change not seen yet. */
function BoardButton({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const open = panelStack.value.at(-1)?.kind === "board" && panelStack.value.at(-1)?.conversationId === conversation.id;
  const unseen = !open && boardUnseen(store.profileId, conversation.id);
  const tick = boardTick(store.profileId, conversation.id);
  const supported = info.value?.capabilities?.includes("board");
  const [present, setPresent] = useState(false);
  useEffect(() => {
    if (!supported) return;
    let live = true;
    // Do not open a frame, mark it seen, or start a data feed on discovery.
    readBoard(store.profileId, conversation.id).then(
      (board) => { if (live) setPresent(!!board.revision && !!(board.html || board.template)); },
      () => { if (live) setPresent(false); },
    );
    return () => { live = false; };
  }, [store, conversation.id, tick, supported]);
  return (
    <span class="board-btn">
      <Tooltip text={open ? "Close conversation board" : "Open conversation board"}>
        <button type="button" class={`outline-trigger board-trigger${present ? " available" : ""}`} aria-expanded={open}
          aria-label={unseen ? "Board (changed)" : "Board"} onClick={() => (open ? closePanel() : openBoardPanel(conversation.id))}>
          <Icon name="layers" /><span>Board</span>
        </button>
      </Tooltip>
      {unseen && <span class="board-dot" data-probe="board-dot" />}
    </span>
  );
}

function LatestPill({ r }: { r: Reading }) {
  const { words, work } = r.fresh.value;
  return (
    <button type="button" class="latest-pill" data-probe="latest-pill" onClick={() => r.toLatest()}>
      <Icon name="arrowDown" size={14} />
      {words ? `${words} new` : work ? "Working…" : "Latest"}
    </button>
  );
}

export function ConversationPane({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const Transcript = slots.transcript;
  const Composer = slots.composer;
  const scroller = useRef<HTMLDivElement>(null);
  const title = useRef<HTMLHeadingElement>(null);
  const more = useRef<HTMLSpanElement>(null);
  const [compact, setCompact] = useState(false);
  const [menu, setMenu] = useState(false);
  const key = readingKey(store.profileId, conversation.id);
  const r = reading(key);
  useLayoutEffect(() => {
    const el = scroller.current!;
    const off = r.attach(el, el.firstElementChild as HTMLElement);
    return () => {
      off();
      closeReading(key);
    };
  }, []);
  useLayoutEffect(() => {
    const el = scroller.current!;
    const check = () => setCompact(!!title.current && title.current.getBoundingClientRect().top < el.getBoundingClientRect().top);
    check();
    el.addEventListener("scroll", check, { passive: true });
    return () => el.removeEventListener("scroll", check);
  }, []);
  useLayoutEffect(() => {
    const page = { profileId: store.profileId, conversationId: conversation.id };
    onScreen.value = page;
    return () => {
      if (onScreen.peek() === page) onScreen.value = null;
    };
  }, []);
  const archived = conversation.origin === "archive";
  const name = conversationTitle(conversation);
  const panelOpen = panelStack.value.some((t) => t.conversationId === conversation.id);
  return (
    <section class="main conversation-pane" aria-label={name}>
      <header class="bar main-bar">
        <PhoneBack />
        {prefs.value.sidebarCollapsed && <IconButton icon="panelLeft" label="Show sidebar" shortcut="⌘⌥S" class="sb-show" onClick={toggleSidebar} />}
        {!compact && <span class="view-kind t1">{archived ? "Imported history" : conversation.resident ? "Resident" : conversation.parent_id ? "Subagent" : "Conversation"}</span>}
        {compact && <span class="ctitle t1"><RenameTitle store={store} conversation={conversation} /></span>}
        <span class="spacer" />
        <Outline key={`${store.profileId}/${conversation.id}`} profile={store.profileId} id={conversation.id} resident={!!conversation.resident} scroll={scroller} />
        {!archived && (
          <>
            <span ref={more}>
              <IconButton icon="more" label="Conversation" on={menu} onClick={() => setMenu(!menu)} />
            </span>
            {conversation.resident && (info.value?.capabilities ?? []).includes("resident.manage") && <IconButton icon="sliders" label="Resident settings" onClick={openResidentSettings} />}
            <BoardButton store={store} conversation={conversation} />
            <IconButton icon="panelRight" label="Side panel" shortcut="⌘I" on={panelOpen} onClick={togglePanel} />
            {menu && <ConversationMenu store={store} conversation={conversation} anchor={more.current} onClose={() => setMenu(false)} />}
          </>
        )}
      </header>
      <div ref={scroller} class="scroll transcript-scroll" data-scroll="transcript">
        <div class="measure">
          <PageHeader store={store} conversation={conversation} titleRef={title} />
          {Transcript && <Transcript store={store} conversation={conversation} />}
        </div>
      </div>
      <div class="dock" data-probe="dock">
        {r.mode.value === "reading" && <LatestPill r={r} />}
        <HiddenReminders store={store} conversation={conversation} />
        <div class="measure composer-slot">
          {archived ? (
            <p class="readonly">Imported history · Read-only</p>
          ) : conversation.writable || conversation.resident ? (
            Composer && <Composer store={store} conversation={conversation} />
          ) : (
            <ReadOnly store={store} conversation={conversation} />
          )}
        </div>
      </div>
    </section>
  );
}
