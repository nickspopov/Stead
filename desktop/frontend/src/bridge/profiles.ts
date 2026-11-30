// Profile lifecycle calls of a host root (stead host HTTP API): create,
// rename, start/stop/restart, archive. They are daemon-wide (the id is an
// argument) and answer the changed Profile; the page reloads the list after each.

import type { Profile } from "./types";
import { daemon } from "./wails";

export type Lifecycle = "start" | "stop" | "restart";

/** CreateProfile: "" id derives it from the name; "" model keeps the default agent's; copyHuman copies human.md from it. */
export const CreateProfile = (id: string, name: string, role: string, model: string, copyHuman: boolean) =>
  daemon<Profile>("CreateProfile", id, name, role, model, copyHuman);
export const RenameProfile = (id: string, name: string) => daemon<Profile>("RenameProfile", id, name);
export const ProfileLifecycle = (id: string, action: Lifecycle) => daemon<Profile>("ProfileLifecycle", id, action);
/** ArchiveProfile moves the agent to <root>/archive/; the host refuses default and a running agent. */
export const ArchiveProfile = (id: string) => daemon<{ id: string; archive: string }>("ArchiveProfile", id);

/** slugify proposes an id from a display name: the host's `[a-z0-9][a-z0-9-]{0,31}`. */
export function slugify(name: string): string {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 32)
    .replace(/-+$/, "");
}

export const validID = (id: string) => /^[a-z0-9][a-z0-9-]{0,31}$/.test(id);
