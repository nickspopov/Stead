// Phone layout (web page below phoneWidth): the conversation list is its own
// screen; a conversation, Now, Memory and Board open over it with a back button,
// and a subagent, the side panel, an open memory file or an overlay over those.
// Each screen is a browser history entry, so the Back gesture walks the same stack.
import { batch, computed, effect } from "@preact/signals";
import { phoneBoardOpen } from "../board/state";
import { viewer } from "../media/file";
import { lightbox } from "../media/lightbox";
import { memoryState } from "../memory/state";
import { closePalette, palette } from "../palette/state";
import { backPanel, closePanel, panelStack } from "../panel/state";
import { pickerQuery } from "../picker/state";
import { residentSheet } from "../resident/open";
import { activeStore } from "../state/profile";
import { stopSheet } from "../stop/sheet";
import { IconButton } from "../ui/Button";
import { queueSheet } from "../work/cancel-queued";
import { newAgentOpen } from "./agents";
import { shownConversation } from "./data";
import { closeLocalSheet } from "./local-sheet";
import { agentOpen, createOpen, phone, renameTarget, section, settingsOpen, startOpen } from "./state";

/** Overlays over any screen, topmost first: Back dismisses the first one open. */
const overlays: { open: () => boolean; close: () => void }[] = [
  { open: () => !!lightbox.value, close: () => (lightbox.value = null) },
  { open: () => !!viewer.value, close: () => (viewer.value = null) },
  { open: () => !!palette.value, close: closePalette },
  { open: () => !!queueSheet.value, close: () => (queueSheet.value = null) },
  { open: () => !!stopSheet.value, close: () => (stopSheet.value = null) },
  { open: () => !!closeLocalSheet.value, close: () => closeLocalSheet.value?.() },
  { open: () => pickerQuery.value !== null, close: () => (pickerQuery.value = null) },
  { open: () => newAgentOpen.value, close: () => (newAgentOpen.value = false) },
  { open: () => settingsOpen.value, close: () => (settingsOpen.value = false) },
  { open: () => agentOpen.value, close: () => (agentOpen.value = false) },
  { open: () => createOpen.value, close: () => (createOpen.value = false) },
  { open: () => !!residentSheet.value, close: () => (residentSheet.value = null) },
  { open: () => !!renameTarget.value, close: () => (renameTarget.value = null) },
];

const memoryFileVisible = computed(() => {
  const s = memoryState(activeStore.value);
  return s.tab.value === "files" && !!s.selected.value;
});

/** phoneDepth counts the screens on the stack: 1 is the list. */
export const phoneDepth = computed(() => {
  const store = activeStore.value;
  let depth = 1 + overlays.filter((o) => o.open()).length;
  if (section.value === "memory") {
    depth += memoryFileVisible.value ? 2 : 1;
  } else if (section.value === "board") {
    depth += phoneBoardOpen.value ? 2 : 1;
  } else if (section.value !== "conversations") {
    depth += 1;
  } else if (shownConversation(store)) {
    depth += 1 + store.childPath.value.length + panelStack.value.length;
  } else if (startOpen.value) {
    depth += 1;
  }
  return depth;
});

/** phoneBack closes the top screen: an overlay (lightbox, palette, picker, sheet), the panel, a subagent, a memory file, else returns to the list. */
export function phoneBack(): void {
  const store = activeStore.value;
  const overlay = overlays.find((o) => o.open());
  if (overlay) {
    overlay.close();
  } else if (section.value === "conversations" && panelStack.value.length) {
    if (panelStack.value.length > 1) {
      backPanel();
    } else {
      closePanel();
    }
  } else if (section.value === "conversations" && store.childPath.value.length) {
    store.childPath.value = store.childPath.value.slice(0, -1);
  } else if (section.value === "memory" && memoryFileVisible.value) {
    memoryState(store).selected.value = null;
  } else if (section.value === "board" && phoneBoardOpen.value) {
    phoneBoardOpen.value = false;
  } else {
    section.value = "conversations";
    store.selected.value = "";
    startOpen.value = false;
  }
}

const depthOf = (state: unknown) => (state as { steadDepth?: number } | null)?.steadDepth ?? 1;

/**
 * installPhoneHistory mirrors phoneDepth into history entries on a phone: a deeper
 * screen pushes one entry per level, a screen closed in the app goes back as many,
 * and a browser Back (popstate) closes screens down to the entry's depth.
 */
export function installPhoneHistory(): () => void {
  // Nothing touches history until the page is first in the phone layout: the desktop app and
  // a wide browser window keep their history as it is.
  let started = false;
  // The depth of the current entry. history.go() lands later (popstate), so at most
  // one is in flight; its popstate is ours, not the owner's, and syncs again.
  let at = 1;
  let going = false;
  const sync = () => {
    const want = phoneDepth.peek();
    if (!phone.peek()) {
      return;
    }
    if (!started) {
      started = true;
      if (!history.state?.steadDepth) {
        history.replaceState({ ...history.state, steadDepth: 1 }, "");
      }
      at = depthOf(history.state);
      window.addEventListener("popstate", onPop);
    }
    if (going) {
      return;
    }
    for (; at < want; at++) {
      history.pushState({ steadDepth: at + 1 }, "");
    }
    if (want < at) {
      going = true;
      history.go(want - at);
    }
  };
  const onPop = (e: PopStateEvent) => {
    at = depthOf(e.state);
    if (going) {
      going = false;
    } else if (phone.peek()) {
      batch(() => {
        for (let n = phoneDepth.peek(); n > at; n--) {
          phoneBack();
        }
      });
    }
    // A screen closed meanwhile, or Forward to a screen the app no longer has.
    sync();
  };
  const dispose = effect(() => {
    phoneDepth.value;
    phone.value;
    sync();
  });
  return () => {
    dispose();
    window.removeEventListener("popstate", onPop);
  };
}

export function PhoneBack() {
  return phone.value ? <IconButton icon="chevronLeft" label="Back" class="phone-back" onClick={phoneBack} /> : null;
}
