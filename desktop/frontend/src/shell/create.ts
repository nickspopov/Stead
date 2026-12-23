// Creating a conversation, for the start screen (which keeps its own attempt) and the New conversation form.

import type { CreateConversationPayload } from "../bridge/types";
import * as bridge from "../bridge/wails";
import type { ProfileStore } from "../state/profile";

/**
 * creator sends the conversation.create of the form with one request id per command: a retry
 * after an unknown outcome cannot create twice, and an edited form is a new
 * command. firstID names the offered name of an unnamed conversation.
 */
export function creator(store: ProfileStore) {
  const firstID = bridge.requestID();
  const requests = new Map<string, string>();
  return {
    firstID,
    async create(payload: CreateConversationPayload): Promise<string> {
      const key = JSON.stringify(payload);
      const request = requests.get(key) ?? (requests.size ? bridge.requestID() : firstID);
      requests.set(key, request);
      return createConversation(store, request, payload);
    },
  };
}

/** createConversation resolves with the conversation's id; it throws an ApiError, or an Error when nothing was confirmed. */
export async function createConversation(store: ProfileStore, request: string, payload: CreateConversationPayload): Promise<string> {
  const receipt = await bridge.CreateConversation(store.profileId, request, payload);
  if (receipt.status === "rejected" || !receipt.conversation_id) {
    throw new Error(receipt.detail || "The daemon did not confirm the conversation.");
  }
  return receipt.conversation_id;
}

const maxTitle = 60;
/** The host takes 200 bytes; a number or a mark may follow. */
const maxTitleBytes = 180;

/** titleOf names a conversation after its first message: the first sentence, at most 60 characters, unlike the taken names. */
export function titleOf(text: string, taken: ReadonlySet<string>): string {
  const line = text.split("\n").map((l) => l.replace(/[\s\p{Cc}]+/gu, " ").trim()).find(Boolean) ?? "";
  const sentence = /^.*?[.!?](?=\s|$)/u.exec(line)?.[0] ?? line;
  const runes = [...sentence];
  let title = sentence.replace(/[.!]+$/, "").trimEnd();
  if (runes.length > maxTitle) {
    const cut = runes.slice(0, maxTitle).join("");
    title = `${cut.replace(/\s+\S*$/, "")}…`;
  }
  while (new TextEncoder().encode(title).length > maxTitleBytes) {
    title = [...title].slice(0, -1).join("");
  }
  title = title.trimEnd() || "New conversation";
  let name = title;
  for (let n = 2; taken.has(name); n++) {
    name = `${title} ${n}`;
  }
  return name;
}
