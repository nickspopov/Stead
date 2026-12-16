// The Resident's view (Chat or Activity) per conversation, shared by the
// transcript slot and the ⇧⌘A shortcut. In memory: a restart opens Chat.
import { signal } from "@preact/signals";

export type ResidentView = "chat" | "activity";

const views = signal<Record<string, ResidentView>>({});

const key = (profileId: string, conversationId: string) => `${profileId}/${conversationId}`;

/** residentView is the view shown for the Resident conversationId of profileId; Chat by default. */
export function residentView(profileId: string, conversationId: string): ResidentView {
  return views.value[key(profileId, conversationId)] ?? "chat";
}

/** setResidentView chooses the view the Resident shows until it is changed again. */
export function setResidentView(profileId: string, conversationId: string, view: ResidentView): void {
  views.value = { ...views.value, [key(profileId, conversationId)]: view };
}

export function toggleResidentView(profileId: string, conversationId: string): void {
  setResidentView(profileId, conversationId, residentView(profileId, conversationId) === "chat" ? "activity" : "chat");
}
