// Views of other items mount into the shell through these slots; the entry
// (src/main.tsx) fills them. An empty slot renders nothing.

import type { ComponentType } from "preact";
import type { Conversation, RunState } from "../bridge/types";
import type { ProfileStore } from "../state/profile";

export interface ConversationProps {
  store: ProfileStore;
  conversation: Conversation;
}

export interface SectionProps {
  store: ProfileStore;
}

export interface Slots {
  /** Rows of the selected conversation, inside the pane's scroller after the page header. */
  transcript?: ComponentType<ConversationProps>;
  /** The composer of a writable conversation, in the pane's dock. */
  composer?: ComponentType<ConversationProps>;
  /** Page bodies below the shell's bar: now (⌘2), memory (⌘3), and agent = the Agent sheet body (⌘,). */
  sections: Partial<Record<string, ComponentType<SectionProps>>>;
  /** Posts the first message of a new conversation; null when nothing was posted, else why it was refused, "" when it was not. */
  sendFirst?: (profileId: string, conversationId: string, text: string, attachments: readonly string[]) => Promise<string> | null;
  /** Adds text to the draft of a conversation. */
  addDraft?: (profileId: string, conversationId: string, text: string) => void;
  /** The side panel (spec §3.2); docked as a grid column or as an overlay over main. */
  panel?: ComponentType<{ overlay: boolean }>;
  /** Host resources, bottom-left of the sidebar (spec §6.3). */
  resources?: ComponentType;
  /** Replaces the home chooser under Settings, Connection (the web page's sign-out). */
  connection?: ComponentType;
  notifications?: ComponentType;
  /** Signing in to a model provider; the desktop app only. */
  signIn?: {
    /** The provider the active agent's model needs a sign-in to, "" for none, undefined while unknown. */
    needed: () => string | undefined;
    refresh: () => void;
    can: (provider: string) => boolean;
    Connect: ComponentType;
    Line: ComponentType<{ provider: string; since?: string }>;
    AfterRun: ComponentType<{ provider: string; run: RunState }>;
    Accounts: ComponentType;
  };
  /** Voice controls beside Send and the floating voice panel; available in desktop and web. */
  voice?: { controls: ComponentType<ConversationProps>; panel: ComponentType; end: () => Promise<void> | undefined };
  /** Always-mounted overlays (stop and cancel sheets). */
  overlays: ComponentType[];
  /** Counts for the agent tile and the Now nav item. */
  counts: { now?: () => number; subagents?: () => number };
  /** Conversations with a subagent or shell still running, whether or not they run themselves. */
  working?: (store: ProfileStore) => ReadonlySet<string>;
}

export const slots: Slots = { sections: {}, overlays: [], counts: {} };

const none: ReadonlySet<string> = new Set();
export const workingIn = (store: ProfileStore): ReadonlySet<string> => slots.working?.(store) ?? none;
