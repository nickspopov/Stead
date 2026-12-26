// Typed calls to the bound Go App (desktop/app.go, desktop/bindings.go).
// Profile-scoped methods take the profile id first. Every data method answers
// with a Reply {generation, profile_id, data}; a reply from another generation
// or profile is rejected as stale, like the Go side's stale_generation error.

import { generation } from "./events";
import type * as api from "./types";

type Bound = (...args: unknown[]) => Promise<unknown>;

declare global {
  interface Window {
    go: { main: { App: Record<string, Bound> } };
    runtime: { EventsOn(name: string, callback: (data: any) => void): () => void };
  }
}

export const staleGeneration = "stale_generation";

export function isStale(err: unknown): boolean {
  return (err as api.ApiError | undefined)?.code === staleGeneration;
}

/** toError parses the Go error JSON {code, message, retryable}. */
export function toError(err: unknown): api.ApiError {
  try {
    const parsed = JSON.parse(String(err));
    if (parsed && typeof parsed.code === "string") {
      return parsed as api.ApiError;
    }
  } catch {
    // not JSON: a Wails or JavaScript failure
  }
  return { code: "unknown", message: String(err), retryable: false };
}

async function invoke<T>(method: string, profile: string, args: unknown[]): Promise<T> {
  let reply: api.Reply<T>;
  try {
    reply = (await window.go.main.App[method](...args)) as api.Reply<T>;
  } catch (err) {
    throw toError(err);
  }
  if (reply.generation !== generation.value || (reply.profile_id ?? "") !== profile) {
    const stale: api.ApiError = { code: staleGeneration, message: "reply from another connection or profile", retryable: false };
    throw stale;
  }
  return reply.data;
}

export const daemon = <T>(method: string, ...args: unknown[]) => invoke<T>(method, "", args);
/** scoped calls a profile-scoped binding and unwraps its Reply. */
export const scoped = <T>(method: string, profile: string, ...args: unknown[]) => invoke<T>(method, profile, [profile, ...args]);

export async function Home(): Promise<api.HomeState> {
  return (await window.go.main.App.Home()) as api.HomeState;
}

/** ChooseHome opens the native folder dialog; the page reads the outcome from the result. */
export async function ChooseHome(): Promise<api.HomeState> {
  try {
    return (await window.go.main.App.ChooseHome()) as api.HomeState;
  } catch (err) {
    throw toError(err);
  }
}

export async function KnownHomes(): Promise<api.KnownHome[]> {
  return (await window.go.main.App.KnownHomes()) as api.KnownHome[];
}

/** AttachHome attaches to one of KnownHomes and remembers it. */
export async function AttachHome(path: string): Promise<api.HomeState> {
  try {
    return (await window.go.main.App.AttachHome(path)) as api.HomeState;
  } catch (err) {
    throw toError(err);
  }
}

/** OpenURL opens an http/https link in the browser; Go asks before a non-loopback host. Resolves whether it opened. */
export async function OpenURL(url: string): Promise<boolean> {
  try {
    return (await window.go.main.App.OpenURL(url)) as boolean;
  } catch (err) {
    throw toError(err);
  }
}

/** OpenBoardURL opens an http/https link from an untrusted board; Go always asks before opening. */
export async function OpenBoardURL(url: string): Promise<boolean> {
  try {
    return (await window.go.main.App.OpenBoardURL(url)) as boolean;
  } catch (err) {
    throw toError(err);
  }
}

export async function OpenBoardWindow(profile: string, scope: string, prefs: api.BoardWindowPrefs): Promise<void> {
  try {
    await window.go.main.App.OpenBoardWindow(profile, scope, prefs);
  } catch (err) {
    throw toError(err);
  }
}

export async function SetBoardWindowPrefs(prefs: api.BoardWindowPrefs): Promise<void> {
  try {
    await window.go.main.App.SetBoardWindowPrefs(prefs);
  } catch (err) {
    throw toError(err);
  }
}

/** ChooseDirectory opens the native folder dialog; "" means cancelled. */
export async function ChooseDirectory(): Promise<string> {
  try {
    return (await window.go.main.App.ChooseDirectory()) as string;
  } catch (err) {
    throw toError(err);
  }
}

export const Profiles = () => daemon<api.ProfileList>("Profiles");
export const Info = () => daemon<api.Info>("Info");
export const Models = () => daemon<api.ModelCatalog>("Models");
export const HostResources = () => daemon<api.HostResources>("HostResources");

export const Conversations = (p: string, origin: string, limit: number, cursor: string) =>
  scoped<api.ConversationList>("Conversations", p, origin, limit, cursor);
export const Snapshot = (p: string, conversationID: string, limit: number) => scoped<api.Snapshot>("Snapshot", p, conversationID, limit);
export const History = (p: string, conversationID: string, beforeMessageID: number, limit: number) =>
  scoped<api.HistoryPage>("History", p, conversationID, beforeMessageID, limit);
export const HistoryAfter = (p: string, conversationID: string, afterMessageID: number, limit: number) =>
  scoped<api.HistoryPage>("HistoryAfter", p, conversationID, afterMessageID, limit);
/** Chat reads the Resident's chat; before "" is the newest page, else a page's next_before. */
export const Chat = (p: string, conversationID: string, before: string, limit: number) =>
  scoped<api.ChatPage>("Chat", p, conversationID, before, limit);
/** ChatAround reads the Chat items around the item with this key; not_in_chat when it is no Chat item. */
export const ChatAround = (p: string, conversationID: string, key: string, limit: number) =>
  scoped<api.ChatPage>("ChatAround", p, conversationID, key, limit);
/** ChatAfter reads the Chat items after a page's next_after, oldest first. */
export const ChatAfter = (p: string, conversationID: string, after: string, limit: number) =>
  scoped<api.ChatPage>("ChatAfter", p, conversationID, after, limit);
export const Work = (p: string, rootID: string) => scoped<api.WorkTree>("Work", p, rootID);
export const Jobs = (p: string) => scoped<api.JobList>("Jobs", p);
export const Shells = (p: string, conversationID: string) => scoped<api.ShellList>("Shells", p, conversationID);
export const ShellTail = (p: string, conversationID: string, shellID: string, lines: number) =>
  scoped<api.ShellTail>("ShellTail", p, conversationID, shellID, lines);
export const Kernel = (p: string, conversationID: string) => scoped<api.KernelSummary>("Kernel", p, conversationID);
export const Timings = (p: string, conversationID: string, last: number) => scoped<api.Timings>("Timings", p, conversationID, last);
export const MemoryTree = (p: string, revision: string, dir: string) => scoped<api.MemoryListing>("MemoryTree", p, revision, dir);
export const MemoryStats = (p: string, revision: string) => scoped<api.MemoryStats>("MemoryStats", p, revision);
export const MemoryFile = (p: string, revision: string, path: string) => scoped<api.MemoryFile>("MemoryFile", p, revision, path);
/** MemoryHistory pages a file's versions at a pinned revision; cursor "" is the newest page, else next_cursor. */
export const MemoryHistory = (p: string, revision: string, path: string, cursor: string, limit: number) =>
  scoped<api.MemoryHistory>("MemoryHistory", p, revision, path, cursor, limit);
/** MemoryVersion reads a file at commit beside its previous version. */
export const MemoryVersion = (p: string, revision: string, commit: string, path: string) => scoped<api.MemoryVersionPair>("MemoryVersion", p, revision, commit, path);
export const Model = (p: string, conversationID: string) => scoped<api.ModelState>("Model", p, conversationID);

export const CreateConversation = (p: string, requestID: string, conversation: api.CreateConversationPayload) =>
  scoped<api.Receipt>("CreateConversation", p, requestID, conversation);
export const RenameConversation = (p: string, requestID: string, conversationID: string, name: string) =>
  scoped<api.Receipt>("RenameConversation", p, requestID, conversationID, name);
export const SetConversationBackground = (p: string, requestID: string, conversationID: string, background: boolean) =>
  scoped<api.Receipt>("SetConversationBackground", p, requestID, conversationID, background);
/** PinConversation pins one root conversation after the others, or unpins it, on every device. */
export const PinConversation = (p: string, requestID: string, conversationID: string, pinned: boolean) =>
  scoped<api.Receipt>("PinConversation", p, requestID, conversationID, pinned);
/** ImportPins hands over pins this page kept before they were shared (state/pins.ts). */
export const ImportPins = (p: string, conversationIDs: string[]) => scoped<unknown>("ImportPins", p, conversationIDs);
/** Seen reports what the page has shown the owner; repeats and late reports are harmless. */
export const Seen = (p: string, conversationID: string, report: api.SeenReport) => scoped<unknown>("Seen", p, conversationID, report);
/** ReminderDone and ReminderSnooze answer one showing (revision) of a reminder; conflict when it was answered already. until is RFC3339. */
export const ReminderDone = (p: string, requestID: string, conversationID: string, reminderID: string, revision: number) =>
  scoped<api.Receipt>("ReminderDone", p, requestID, conversationID, reminderID, revision);
export const ReminderSnooze = (p: string, requestID: string, conversationID: string, reminderID: string, revision: number, until: string) =>
  scoped<api.Receipt>("ReminderSnooze", p, requestID, conversationID, reminderID, revision, until);
/** ReminderKickOff sends the reminder's text as the owner's message, which closes it; one showing sends one message however often it is called. epoch is the Resident's, else 0. */
export const ReminderKickOff = (p: string, requestID: string, conversationID: string, reminderID: string, revision: number, mode: api.InputMode, epoch: number) =>
  scoped<api.Receipt>("ReminderKickOff", p, requestID, conversationID, reminderID, revision, mode, epoch);
/** Submit sends input; replyTo is the m:<message id> of the agent message it replies to ("" for none; capability input.reply_to). */
export const Submit = (p: string, requestID: string, conversationID: string, text: string, mode: api.InputMode, attachmentIDs: string[] = [], replyTo = "") =>
  scoped<api.Receipt>("Submit", p, requestID, conversationID, text, mode, attachmentIDs, replyTo);
/** SubmitGoal is Submit with text as the goal of the conversation; replaces is the unfinished goal the owner agreed to replace, epoch the Resident's, else 0. */
export const SubmitGoal = (p: string, requestID: string, conversationID: string, text: string, mode: api.InputMode, attachmentIDs: string[], epoch: number, replyTo: string, replaces: string) =>
  scoped<api.Receipt>("SubmitGoal", p, requestID, conversationID, text, mode, attachmentIDs, epoch, replyTo, replaces);
/** GoalCommand is goal.pause, goal.resume, goal.clear or goal.close for one goal; repeating it is harmless. */
export const GoalCommand = (p: string, requestID: string, conversationID: string, type: "goal.pause" | "goal.resume" | "goal.clear" | "goal.close", goalID: string) =>
  scoped<api.Receipt>("GoalCommand", p, requestID, conversationID, type, goalID);
/** GoalEdit changes the text of a goal; revision is that of the text it was made from. */
export const GoalEdit = (p: string, requestID: string, conversationID: string, goalID: string, revision: string, text: string) =>
  scoped<api.Receipt>("GoalEdit", p, requestID, conversationID, goalID, revision, text);
export const Stop = (p: string, requestID: string, conversationID: string, expectedRunID: string) =>
  scoped<api.Receipt>("Stop", p, requestID, conversationID, expectedRunID);
export const Receipt = (p: string, requestID: string) => scoped<api.Receipt>("Receipt", p, requestID);
export const SetModel = (p: string, requestID: string, conversationID: string, provider: string, model: string, thinking: string) =>
  scoped<api.Receipt>("SetModel", p, requestID, conversationID, provider, model, thinking);
/** ContextSizes lists the known context sizes of the profile's models; refresh lets the daemon ask the provider first, which can take seconds. */
export const ContextSizes = (p: string, refresh: boolean) => scoped<api.ContextSizes>("ContextSizes", p, refresh);
/** SetContextSize chooses a model's size for every conversation of the profile from its next run; repeating it is harmless. */
export const SetContextSize = (p: string, provider: string, model: string, size: "standard" | "maximum") =>
  scoped<api.ContextSizes>("SetContextSize", p, provider, model, size);

/** NativeTools lists the claude CLI's own tools, in about a second; NativeConnectors the connectors of the owner's Claude account, in several. */
export const NativeTools = (p: string) => scoped<{ tools: api.NativeTool[] }>("NativeTools", p);
export const NativeConnectors = (p: string) => scoped<{ tools: api.NativeTool[] }>("NativeConnectors", p);
/** SetNativeTool turns one tool of a claude-cli conversation or subagent on or off from its next run. */
export const SetNativeTool = (p: string, requestID: string, conversationID: string, tool: string, on: boolean) =>
  scoped<api.Receipt>("SetNativeTool", p, requestID, conversationID, tool, on);

/** OwnerInstructions reads the profile's owner instructions and current revision. */
export const OwnerInstructions = (p: string) => scoped<api.OwnerInstructionsView>("OwnerInstructions", p);
/** SaveOwnerInstructions writes owner instructions against the expected revision. */
export const SaveOwnerInstructions = (p: string, payload: api.OwnerInstructionsRequest) =>
  scoped<api.OwnerInstructionsView>("SaveOwnerInstructions", p, payload);

/** Resident reads the profile's Resident; null when it has none. */
export const Resident = (p: string) => scoped<api.Resident | null>("Resident", p);
/** ResidentCreate runs resident.create; retry a lost reply with the same requestID. */
export const ResidentCreate = (p: string, requestID: string, payload: api.ResidentCreatePayload) =>
  scoped<api.Receipt>("ResidentCreate", p, requestID, payload);
/** ResidentMode switches On or Off; after a lost reply read Resident again instead of repeating it. */
export const ResidentMode = (p: string, payload: api.ResidentModeRequest) => scoped<api.Resident>("ResidentMode", p, payload);
export const ResidentSettings = (p: string) => scoped<api.ResidentSettingsView>("ResidentSettings", p);
/** ResidentDefaults reads the absent view with the defaults fitted to a model; it refuses while a Resident exists. */
export const ResidentDefaults = (p: string, provider: string, model: string) => scoped<api.ResidentSettingsView>("ResidentDefaults", p, provider, model);
export const ResidentSave = (p: string, payload: api.ResidentSettingsRequest) => scoped<api.ResidentSettingsView>("ResidentSave", p, payload);
export const ResidentHeartbeat = (p: string, payload: api.ResidentHeartbeatRequest) =>
  scoped<api.ResidentHeartbeatReply>("ResidentHeartbeat", p, payload);
/** ResidentInspection reads the overview, or with runsBefore or foldsBefore (0 omits) one older page. */
export const ResidentInspection = (p: string, runsBefore = 0, foldsBefore = 0) =>
  scoped<api.ResidentInspection>("ResidentInspection", p, runsBefore, foldsBefore);
/** SubmitResident is Submit with attachments and a reply link (a Chat key, "" for none), admitted only while the Resident is On at epoch. */
export const SubmitResident = (p: string, requestID: string, conversationID: string, text: string, mode: api.InputMode, attachmentIDs: string[], epoch: number, replyTo = "") =>
  scoped<api.Receipt>("SubmitResident", p, requestID, conversationID, text, mode, attachmentIDs, epoch, replyTo);

/** ResidentVoicePreview reads the starting transcript of a Resident voice call. */
export const ResidentVoicePreview = (p: string, conversationID: string) => scoped<api.ResidentVoicePreview>("ResidentVoicePreview", p, conversationID);

/** requestID makes a client request id; retries of one command reuse it. */
export function requestID(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return "desktop-" + Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}
