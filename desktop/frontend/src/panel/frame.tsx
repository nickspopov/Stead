// The side-panel frame (spec §4.4): 48 px bar with back, icon, title and close;
// a scrolling body; an optional footer with actions.
import type { ComponentChildren } from "preact";
import { IconButton } from "../ui/Button";
import { Tooltip } from "../ui/Tooltip";
import { activeStore, type ProfileStore } from "../state/profile";
import type { Conversation } from "../bridge/types";
import { backPanel, closePanel, panelStack } from "./state";

export function Frame({ lead, heading, foot, children }: { lead?: ComponentChildren; heading: string; foot?: ComponentChildren; children: ComponentChildren }) {
  return (
    <>
      <div class="bar">
        {panelStack.value.length > 1 && <IconButton icon="chevronLeft" label="Back" onClick={backPanel} />}
        {lead}
        <Tooltip text={heading}>
          <span class="ptitle">{heading}</span>
        </Tooltip>
        <IconButton icon="x" label="Close" shortcut="⌘I" onClick={closePanel} />
      </div>
      <div class="pbody">{children}</div>
      {foot && <div class="pfoot">{foot}</div>}
    </>
  );
}

export interface ViewProps {
  store: ProfileStore;
  /** The conversation the panel object belongs to; undefined while the list is loading. */
  conversation: Conversation | undefined;
}

/** viewProps finds the panel's conversation among the open subagents and the profile's list. */
export function viewProps(conversationId: string): ViewProps {
  const store = activeStore.value;
  const conversation = store.childPath.value.find((c) => c.id === conversationId) ?? store.conversations.value.find((c) => c.id === conversationId);
  return { store, conversation };
}

export const resourceKey = (store: ProfileStore, id: string, what: string) => `${store.generation}/${store.profileId}/${id}/${what}`;

export function Loading({ error, what }: { error: string; what: string }) {
  return <p class={error ? "pnote err" : "pnote"}>{error || `Loading ${what}…`}</p>;
}
