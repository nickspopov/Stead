import type { Conversation } from "../bridge/types";
import { pendingSelection } from "../picker/state";
import { info } from "../shell/data";
import type { ProfileStore } from "../state/profile";

// The menu can open before the context read. The engine is authoritative
// when a model switch races the command.
export function compactBlock(c: Conversation, store: ProfileStore): string | undefined {
  if (c.resident) return "Resident manages its own history.";
  const selected = pendingSelection(store, c.id).value;
  const provider = selected?.provider || c.model?.provider || info.value?.default_model?.provider;
  if (provider === "agy") return "This provider manages its own context.";
  if (!c.writable) return "This conversation is read-only.";
  return undefined;
}
