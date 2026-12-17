import type { Conversation } from "../bridge/types";

// The menu can open before the context read. The engine is authoritative
// when a model switch races the command.
export function compactBlock(c: Conversation): string | undefined {
  if (c.resident) return "Resident manages its own history.";
  if (c.model.provider === "agy") return "This provider manages its own context.";
  if (!c.writable) return "This conversation is read-only.";
  return undefined;
}
