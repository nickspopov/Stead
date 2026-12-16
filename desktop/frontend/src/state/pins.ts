// Pinned conversations (D1): per home and profile, in pin order, kept in
// localStorage on this machine only. Without storage they last for the session.
import { signal } from "@preact/signals";
import { home } from "./profile";
import { readLocal, writeLocal } from "./storage";

const pinsKey = "stead.pins.v1";

function load(): Record<string, string[]> {
  try {
    return JSON.parse(readLocal(pinsKey) || "{}");
  } catch {
    return {};
  }
}

const pins = signal(load());

/** homeScope keys per-profile local state so two homes or roots with the same profile id never share it. */
export const homeScope = (profileId: string) => JSON.stringify([home.value?.home ?? "", profileId]);

/** pinned lists the profile's pinned conversation ids in pin order; ids may name conversations not in the list. */
export function pinned(profileId: string): string[] {
  return pins.value[homeScope(profileId)] ?? [];
}

/** togglePin pins conversationId last, or unpins it; returns whether it is pinned now. */
export function togglePin(profileId: string, conversationId: string): boolean {
  const list = pinned(profileId);
  const on = !list.includes(conversationId);
  pins.value = { ...pins.value, [homeScope(profileId)]: on ? [...list, conversationId] : list.filter((id) => id !== conversationId) };
  writeLocal(pinsKey, JSON.stringify(pins.value));
  return on;
}
