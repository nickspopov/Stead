// Agents of a host root (spec §4.6): profile states in the switcher, the
// notice for a profile that is not running, and lifecycle actions. A
// single-home daemon reports profiles without a state; they read as running.
import { signal } from "@preact/signals";
import { generation } from "../bridge/events";
import * as lifecycle from "../bridge/profiles";
import type { ApiError, Profile } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { activeProfileId, home, profiles } from "../state/profile";
import { readLocal, writeLocal } from "../state/storage";
import { Button } from "../ui/Button";
import { Dot } from "../ui/labels";
import { announce } from "./state";

/** The New agent sheet. */
export const newAgentOpen = signal(false);

const agentsKey = "stead.agents.v1";
// Per home path: the agent last active and the one before it (⌃⇧Tab).
const remembered: Record<string, { active: string; previous: string }> = (() => {
  try {
    return JSON.parse(readLocal(agentsKey) || "{}");
  } catch {
    return {};
  }
})();
const here = () => home.value?.home ?? "";

export function rememberedProfile(): string {
  return remembered[here()]?.active ?? "";
}

/** rememberProfile records the switch to id; the profile active before it becomes the previous one (⌃⇧Tab). */
export function rememberProfile(id: string, from: string): void {
  remembered[here()] = { active: id, previous: from };
  writeLocal(agentsKey, JSON.stringify(remembered));
}

/** previousProfile is the agent active before the current one, if it still exists. */
export function previousProfile(): Profile | undefined {
  const previous = remembered[here()]?.previous;
  return previous === activeProfileId.value ? undefined : profiles.value.find((p) => p.id === previous);
}

export const stateOf = (p: Profile) => p.state ?? "running";

export const stateTone = { running: "ok", starting: "run", stopped: undefined, failed: "err" } as const;

/** stateHint is the switcher row's trailing text: the state unless running, and a Slack failure. */
export function stateHint(p: Profile): string {
  const state = stateOf(p);
  const slack = p.slack?.configured && !p.slack.connected && p.slack.error ? "Slack error" : "";
  return [state === "running" ? "" : state, slack].filter(Boolean).join(" · ");
}

/** slackText says what the profile's Slack transport does; "" when it has none. */
export function slackText(p: Profile): string {
  const s = p.slack;
  if (!s?.configured) {
    return "";
  }
  return s.connected ? "connected" : s.error ? `error: ${s.error}` : "not connected";
}

/** refreshProfiles reloads the list; profile.changed events keep it current in between. */
export async function refreshProfiles(): Promise<void> {
  const at = generation.value;
  try {
    const list = await bridge.Profiles();
    if (at !== generation.value) {
      return;
    }
    profiles.value = list.profiles;
  } catch (err) {
    if (!bridge.isStale(err)) {
      announce((err as ApiError).message ?? String(err));
    }
  }
}

/** applyProfileChange folds a profile.changed payload (a Profile, or {id, state: "archived"}) into the list. */
export function applyProfileChange(change: Omit<Profile, "state"> & { state?: Profile["state"] | "archived" }): void {
  const list = profiles.value;
  if (change.state === "archived") {
    profiles.value = list.filter((p) => p.id !== change.id);
    if (activeProfileId.value === change.id) {
      activeProfileId.value = profiles.value[0]?.id ?? "default";
    }
    return;
  }
  const next = change as Profile;
  profiles.value = list.some((p) => p.id === next.id) ? list.map((p) => (p.id === next.id ? next : p)) : [...list, next];
}

export type Action = "start" | "stop" | "restart" | "archive";

const call = (id: string, action: Action): Promise<unknown> => (action === "archive" ? lifecycle.ArchiveProfile(id) : lifecycle.ProfileLifecycle(id, action));

const done: Record<Action, string> = { start: "Starting", stop: "Stopped", restart: "Restarting", archive: "Archived" };

/** profileAction runs one lifecycle call and reloads the list; resolves to the error text, "" on success. */
export async function profileAction(id: string, action: Action): Promise<string> {
  const name = profiles.value.find((p) => p.id === id)?.name ?? id;
  try {
    await call(id, action);
    announce(`${done[action]} ${name}`);
    await refreshProfiles();
    if (action === "archive" && activeProfileId.value === id) {
      activeProfileId.value = profiles.value[0]?.id ?? "default";
    }
    return "";
  } catch (err) {
    const message = (err as ApiError).message ?? String(err);
    announce(message);
    await refreshProfiles();
    return message;
  }
}

/** ProfileNotice sits above the conversation list while the active profile is not running. */
export function ProfileNotice() {
  const p = profiles.value.find((x) => x.id === activeProfileId.value);
  if (!p || stateOf(p) === "running") {
    return null;
  }
  const state = stateOf(p);
  return (
    <div class="profile-notice" role="status">
      <p>
        <Dot tone={stateTone[state]} /> {state === "failed" ? `${p.name} failed` : `${p.name} is ${state}`}
        {p.error ? `: ${p.error}` : "."}
      </p>
      {state !== "starting" && (
        <Button size="sm" onClick={() => void profileAction(p.id, "start")}>
          Start {p.name}
        </Button>
      )}
    </div>
  );
}
