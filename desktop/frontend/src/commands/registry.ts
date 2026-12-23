// Slash and palette commands of the shell. Feature commands (stop, compact,
// context, the Agent sheet sections, memory, …) are registered by their owners.

import { signal } from "@preact/signals";
import { openPanel } from "../panel/state";
import { startConversation } from "../shell/data";
import { createName } from "../shell/sheets";
import { focusComposer, pinSelected, showResident, switchResidentView, switchToPrevious, togglePanel, toggleSidebar } from "../shell/keys";
import { announce, createOpen, section } from "../shell/state";
import { prefs, setPref } from "../state/prefs";
import { profileStore } from "../state/profile";
import { hostOpen } from "../resources";
import { reading, readingKey } from "../transcript/reading";
import { register, type CommandContext } from "./dispatcher";

/** A request to open the model picker of a conversation's composer (`/model [query]`, ⌘⇧M). */
export interface PickerRequest {
  profileId: string;
  conversationId: string;
  query: string;
}

export const pickerRequest = signal<PickerRequest | null>(null);

/** registerCommands registers the commands and returns the unregister function. */
export function registerCommands(): () => void {
  const off = [
    register({
      id: "new",
      title: "New conversation",
      capability: "conversation.create",
      shortcut: "⌘N",
      run: (args) => {
        if (args) {
          createName.value = args;
          createOpen.value = true;
        } else {
          startConversation();
        }
      },
    }),
    register({
      id: "model",
      title: "Switch model…",
      capability: "model.set",
      shortcut: "⌘⇧M",
      run: (args, context) => {
        if (context.conversationId) {
          pickerRequest.value = { profileId: context.profileId, conversationId: context.conversationId, query: args };
        }
      },
    }),
    // Shortcut lines (W2): every global key of shell/keys.ts is also a command; W10 adds the rest.
    register({ id: "go-conversations", title: "Go to Conversations", shortcut: "⌘1", run: () => void (section.value = "conversations") }),
    register({ id: "go-now", title: "Go to Now", shortcut: "⌘2", run: () => void (section.value = "now") }),
    register({ id: "go-memory", title: "Go to Memory", shortcut: "⌘3", run: () => void (section.value = "memory") }),
    register({ id: "panel", title: "Toggle side panel", shortcut: "⌘I", run: togglePanel }),
    register({ id: "sidebar", title: "Toggle sidebar", shortcut: "⌘⌥S", run: toggleSidebar }),
    register({ id: "focus-composer", title: "Focus composer", shortcut: "⌘L", run: focusComposer }),
    register({ id: "previous-agent", title: "Previous agent", shortcut: "⌃⇧Tab", run: switchToPrevious }),
    register({ id: "open-resident", title: "Open Resident", shortcut: "⌘0", run: showResident }),
    register({ id: "pin", title: "Pin or unpin conversation", shortcut: "⇧⌘P", capability: "conversation.pin", run: pinSelected }),
    register({ id: "resident-view", title: "Switch Chat / Activity", shortcut: "⇧⌘A", run: switchResidentView }),
    register({ id: "details", title: "Conversation details", run: (_args, ctx) => void (ctx.conversationId && openPanel({ kind: "details", conversationId: ctx.conversationId })) }),
    register({ id: "copy-cwd", title: "Copy working directory", run: (_args, ctx) => void copyCwd(ctx) }),
    register({ id: "latest", title: "Jump to latest", run: jumpToLatest }),
    register({ id: "theme", title: "Toggle light/dark theme", run: toggleTheme }),
    register({ id: "host-processes", title: "Show host processes", capability: "host.resources", run: showHostProcesses }),
  ];
  return () => off.forEach((f) => f());
}

async function copyCwd(ctx: CommandContext): Promise<void> {
  const cwd = profileStore(ctx.profileId).conversations.value.find((c) => c.id === ctx.conversationId)?.cwd;
  if (cwd) {
    await navigator.clipboard.writeText(cwd);
    announce("Working directory copied");
  }
}

/** jumpToLatest shows the conversation at its bottom in FOLLOWING (spec §5.4). */
function jumpToLatest(_args: string, ctx: CommandContext): void {
  section.value = "conversations";
  if (ctx.conversationId) {
    reading(readingKey(ctx.profileId, ctx.conversationId)).follow();
  }
}

/** toggleTheme switches to the opposite of the theme on screen and stores it as an explicit choice. */
function toggleTheme(): void {
  const appearance = prefs.value.appearance;
  const dark = appearance === "dark" || (appearance === "system" && window.matchMedia("(prefers-color-scheme: dark)").matches);
  setPref("appearance", dark ? "light" : "dark");
}

/** showHostProcesses opens the Host processes popover of the resources block, showing the sidebar first. */
function showHostProcesses(): void {
  setPref("sidebarCollapsed", false);
  hostOpen.value = true;
}
