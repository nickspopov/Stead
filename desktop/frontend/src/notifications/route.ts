// Desktop notification routing: what chat the owner is reading now, and the
// click on a notification that opens its conversation.

import { generation } from "../bridge/events";
import { closePanel } from "../panel/state";
import { palette } from "../palette/state";
import { lightbox } from "../media/lightbox";
import { viewer } from "../media/file";
import { residentSheet } from "../resident/open";
import { conversationTitle, isArchive, refreshList, selectConversation, shownConversation, switchProfile } from "../shell/data";
import { newAgentOpen, stateOf } from "../shell/agents";
import { notice } from "../shell/notice";
import { agentOpen, createOpen, panelMode, renameTarget, section, settingsOpen } from "../shell/state";
import { activeProfileId, activeStore, home, isCurrent, profiles, profileStore } from "../state/profile";
import { transcript } from "../state/transcript";
import { stopSheet } from "../stop/sheet";
import { reading, readingKey } from "../transcript/reading";
import { chatStore, chatViewKey, leaveChatJumps } from "../transcript/resident-chat";
import { residentView, setResidentView } from "../transcript/resident-mode";
import { voice } from "../voice/controller";
import { queueSheet } from "../work/cancel-queued";

export interface NoticeTarget {
  generation: number;
  profile_id: string;
  conversation_id: string;
}

/** A sheet, the palette, a viewer or the overlaid side panel covers the page. */
const covered = () =>
  settingsOpen.value || agentOpen.value || createOpen.value || newAgentOpen.value || !!renameTarget.value || !!residentSheet.value ||
  !!stopSheet.value || !!queueSheet.value || !!palette.value || !!lightbox.value || !!viewer.value || panelMode.value === "overlay";

/**
 * readingChat is the conversation whose newest rows are on screen: the Conversations page uncovered, a
 * live (not archived) conversation following its tail, and for the Resident its Chat view with no quote
 * jump open. Reading older rows, a jumped-to quote or Activity is not reading the chat. Window focus is
 * not checked here. Reads only signals, so an effect re-runs when any of it changes.
 */
export function readingChat(): { profile_id: string; conversation_id: string } | null {
  if (!home.value?.home || home.value.error || section.value !== "conversations" || covered()) {
    return null;
  }
  const store = activeStore.value;
  const shown = shownConversation(store);
  if (!shown || isArchive(shown.id)) {
    return null;
  }
  if (shown.resident) {
    const chat = chatStore(store.profileId, shown.id);
    if (residentView(store.profileId, shown.id) !== "chat" || chat.detached.value || chat.jumps.value.length) {
      return null;
    }
  }
  const rows = shown.resident ? chatStore(store.profileId, shown.id) : transcript(store.profileId, shown.id);
  if (!rows.loaded.value || rows.error.value || reading(readingKey(store.profileId, shown.id)).mode.value !== "following") {
    return null;
  }
  return { profile_id: store.profileId, conversation_id: shown.id };
}

/** The same rule as the keyboard: an open dialog owns the window; its copies while closing are inert. */
const dialogOpen = () => Array.from(document.querySelectorAll('[aria-modal="true"]')).some((m) => !m.closest("[inert]"));

const running = (profileId: string) => {
  const p = profiles.value.find((x) => x.id === profileId);
  return p && stateOf(p) === "running" ? p : undefined;
};

let opening = 0;

/**
 * openNotice shows the conversation a notification names, at its newest rows: its agent, the
 * conversation and, for the Resident, Chat with any quote jump left. The click is consumed, so what it
 * cannot do stays on screen as a notice: a target of an earlier connection, an agent gone or not running,
 * a conversation no longer listed. While a dialog is open (it may hold a draft), or while a voice call
 * runs and the target belongs to another agent (switching would end the call), the notice offers Open,
 * which checks everything again. A later click, or the owner navigating while the list loads, wins.
 * The agent tile's attention rows open conversations through it too; only the notice wording differs.
 */
export async function openNotice(target: NoticeTarget, from: "notification" | "attention" = "notification"): Promise<void> {
  const ticket = ++opening;
  notice.value = null;
  const { profile_id: profileId, conversation_id: id } = target;
  const what = from === "notification" ? "this notification" : "this conversation";
  const gone = () => (notice.value = { text: from === "notification" ? "This notification's conversation is no longer available." : "This conversation is no longer available." });
  if (target.generation !== generation.value || isArchive(id)) {
    gone();
    return;
  }
  const store = profileStore(profileId);
  const find = () => store.conversations.value.find((c) => c.id === id);
  if (running(profileId) && !find()) {
    const before = { store: activeStore.value, shown: shownConversation(activeStore.value)?.id, section: section.value };
    const complete = await refreshList(store);
    const moved = activeStore.value !== before.store || shownConversation(activeStore.value)?.id !== before.shown || section.value !== before.section;
    if (ticket !== opening || !isCurrent(store) || moved) {
      return;
    }
    if (!complete && running(profileId) && !find()) {
      notice.value = { text: "The list of conversations could not be read completely.", action: { label: "Open", run: () => void openNotice(target, from) } };
      return;
    }
  }
  const profile = running(profileId);
  const conversation = find();
  if (!profile || !conversation) {
    const known = profiles.value.find((p) => p.id === profileId);
    if (known && !profile) {
      notice.value = { text: `${known.name} is ${stateOf(known)}; start it to open ${what}.` };
    } else {
      gone();
    }
    return;
  }
  const label = conversation.resident ? profile.name : `${profile.name} · ${conversationTitle(conversation, profileId)}`;
  const other = profileId !== activeProfileId.value;
  const wait = dialogOpen()
    ? `${label}: close the open dialog, then Open.`
    : other && voice.value && voice.value.phase !== "error"
      ? `${label} belongs to another agent; end the voice call, then Open.`
      : "";
  if (wait) {
    notice.value = { text: wait, action: { label: "Open", run: () => void openNotice(target, from) } };
    return;
  }
  if (other) {
    switchProfile(profileId);
  }
  selectConversation(id);
  if (panelMode.value === "overlay") closePanel();
  const page = reading(readingKey(profileId, id));
  if (conversation.resident) {
    setResidentView(profileId, id, "chat");
    const chat = chatStore(profileId, id);
    leaveChatJumps(chat);
    // Activity and Chat share a reader but restore separate positions on render.
    page.persistAs(chatViewKey(chat));
  }
  page.unseenAfter = null;
  page.follow();
}
