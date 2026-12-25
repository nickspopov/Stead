// Connection, profile list and conversation list loading for the shell.
// Transcript data belongs to the transcript store; the shell refreshes lists only.

import { slots, workingIn } from "./slots";
import { effect, signal } from "@preact/signals";
import { adopt, generation } from "../bridge/events";
import * as bridge from "../bridge/wails";
import type { ApiError, Conversation, Envelope, HomeState, Info, KnownHome, Profile, WorkAgent, WorkTree } from "../bridge/types";
import { phoneBoardOpen } from "../board/state";
import { markShown, unseen } from "../state/attention";
import { activeProfileId, activeStore, connection, home, homeScope, isCurrent, profiles, profileStore, type ProfileStore } from "../state/profile";
import { handOverPins } from "../state/pins";
import { beginStart } from "../start/draft";
import { readLocal, writeLocal } from "../state/storage";
import { applyProfileChange, rememberedProfile, rememberProfile, stateOf } from "./agents";
import { announce, archivesOpen, createOpen, handleEnvelope, onScreen, pageVisible, phone, renameTarget, running, section, setRunningList, startOpen } from "./state";

export const info = signal<Info | null>(null);
/** Keys `${generation}/${profile}` whose conversation list has loaded once. */
export const listsLoaded = signal<string[]>([]);

export const listKey = (store: ProfileStore) => `${store.generation}/${store.profileId}`;
/** Keys whose last selected conversation was restored; that happens on the first list read while the profile is active. */
const restored = new Set<string>();

/** isArchive tells an imported, read-only history conversation by its id. */
export const isArchive = (id: string | null | undefined) => !!id?.startsWith("archive-");

function report(store: ProfileStore | null, err: unknown): void {
  if (bridge.isStale(err)) {
    return;
  }
  const message = (err as ApiError).message ?? String(err);
  if (store && isCurrent(store)) {
    store.error.value = message;
  }
  // Another agent's list is read in the background; its errors are not this page's.
  if (!store || store === activeStore.value) {
    announce(message);
  }
}

/** What a read brought: the whole list; part of it, because the list changed while its pages were read; nothing. */
type Outcome = "whole" | "partial" | "failed";

/** A read of the list on its way. A burst of events during it asks for one more, not for one per event. */
interface Pass {
  /**
   * The conversations with an event since the read began, with what it said of their run; "" stands for all.
   * What the read says of them may be older than the event.
   */
  readonly touched: Map<string, boolean | undefined>;
  outcome: Promise<Outcome>;
  next?: Promise<Pass>;
}
const passes = new WeakMap<ProfileStore, Pass>();
/** The conversations whose row a read brought and no event has overtaken since that read began. Any other row may be old. */
const fresh = new WeakMap<ProfileStore, Set<string>>();

/** Listed conversations that the last read did not bring. */
const missed = new WeakMap<ProfileStore, ReadonlySet<string>>();
/** Stores whose first list waited for one more read before it was shown as loaded. */
const waited = new WeakSet<ProfileStore>();

function begin(store: ProfileStore): Pass {
  const active = passes.get(store);
  if (active) {
    return active;
  }
  const pass: Pass = { touched: new Map(), outcome: Promise.resolve("failed") };
  passes.set(store, pass);
  pass.outcome = readList(store, pass.touched).finally(() => passes.delete(store));
  return pass;
}

const following = (store: ProfileStore, pass: Pass) => (pass.next ??= pass.outcome.then(() => begin(store)));

/** invalidateList: a live event changed this conversation (runs: its run started or ended), or any when none is named; a read on its way may not know. */
export function invalidateList(store: ProfileStore, conversationId = "", runs?: boolean): void {
  if (conversationId) {
    fresh.get(store)?.delete(conversationId);
  } else {
    fresh.delete(store);
  }
  const pass = passes.get(store);
  if (pass) {
    pass.touched.set(conversationId, runs ?? pass.touched.get(conversationId));
    void following(store, pass);
  }
}

/**
 * refreshList resolves once a list that was read after the call is in the store:
 * true when it is complete. If events overtook that read, it waits for one more
 * and no longer, so an agent that is never quiet keeps nobody waiting.
 */
export async function refreshList(store: ProfileStore): Promise<boolean> {
  const active = passes.get(store);
  const pass = active ? await following(store, active) : begin(store);
  let outcome = await pass.outcome;
  if (outcome === "partial" && pass.next) {
    outcome = await (await pass.next).outcome;
  }
  return outcome === "whole";
}

/**
 * listCreated puts a conversation that the host has just confirmed into the list,
 * so that it can be opened now: the list itself names a conversation without a run
 * last and can take many pages. It throws when the host cannot show it.
 */
export async function listCreated(store: ProfileStore, id: string): Promise<void> {
  const listed = () => store.conversations.value.some((c) => c.id === id);
  if (listed()) {
    return;
  }
  const { conversation } = await bridge.Snapshot(store.profileId, id, 1);
  if (isCurrent(store) && !listed()) {
    store.conversations.value = [conversation, ...store.conversations.value];
    invalidateList(store, id); // a read that began before the creation must not take it out again
    void refreshList(store);
  }
}

async function readList(store: ProfileStore, touched: Pass["touched"]): Promise<Outcome> {
  try {
    const rows = new Map<string, Conversation>();
    let overlap = false;
    let cursor = "";
    let pages = 0;
    do {
      const page = await bridge.Conversations(store.profileId, "", 0, cursor);
      if (!isCurrent(store)) return "failed";
      pages++;
      for (const c of page.conversations) {
        if (rows.has(c.id)) overlap = true;
        rows.set(c.id, c);
      }
      cursor = page.next_cursor ?? "";
    } while (cursor);
    // A row with an event during the read stays as it is, so that a stale one cannot overwrite newer
    // attention; the pass that the event asked for brings it.
    const before = store.conversations.value;
    const known = new Map(before.map((c) => [c.id, c]));
    const live = (id: string) => touched.has("") || touched.has(id);
    // A goal that the daemon cannot read now stays as it was shown.
    const read = (c: Conversation) => (c.goal_unavailable ? { ...c, goal: known.get(c.id)?.goal } : c);
    // A run or a deletion between two pages can move a row past the read. A listed one that is missing stays
    // for one more read, with its open pane; missing again without an event of its own, it is gone.
    const earlier = missed.get(store);
    const missing = pages > 1 || touched.size ? before.filter((c) => !rows.has(c.id) && (touched.has(c.id) || !earlier?.has(c.id))) : [];
    missed.set(store, new Set(missing.map((c) => c.id)));
    fresh.set(store, new Set([...rows.keys()].filter((id) => !live(id))));
    const partial = overlap || touched.size > 0 || missing.length > 0;
    // What the events said of runs is newer than a row that stays, and than the read of a live one.
    const runs = running.value[store.profileId] ?? [];
    const now = (c: Conversation, active: boolean) => (c.active === active ? c : { ...c, active });
    const kept = (c: Conversation) => now(c, touched.get(c.id) ?? runs.includes(c.id));
    const conversations = [
      ...missing.map(kept),
      ...[...rows.values()].map((c) => (!live(c.id) ? read(c) : known.has(c.id) ? kept(c.goal_unavailable ? { ...known.get(c.id)!, goal_unavailable: true } : known.get(c.id)!) : now(c, touched.get(c.id) ?? c.active))),
    ];
    store.conversations.value = conversations;
    store.error.value = "";
    const listed = new Set(conversations.map((c) => c.id));
    setRunningList(store.profileId, [...conversations.filter((c) => c.active).map((c) => c.id), ...(partial ? runs.filter((id) => !listed.has(id) && !known.has(id)) : [])]);
    const pass = passes.get(store);
    if (missing.length && pass) {
      void following(store, pass);
    } else if (overlap && !pass?.next) {
      retryLater(listRetries, store, (s) => void refreshList(s));
    }
    if (touched.has("") && store === activeStore.value && !restored.has(listKey(store)) && !waited.has(store)) {
      // The stream often connects during the first read, which makes every row uncertain. The page stays as
      // empty as before the read for the one that follows, rather than forget the last conversation.
      waited.add(store);
      return "partial";
    }
    restoreSelection(store);
    if (!listsLoaded.value.includes(listKey(store))) {
      listsLoaded.value = [...listsLoaded.value, listKey(store)];
    }
    handOverKept(store);
    return partial ? "partial" : "whole";
  } catch (err) {
    report(store, err);
    if (waited.has(store) && isCurrent(store) && !listsLoaded.value.includes(listKey(store))) {
      restoreSelection(store);
      listsLoaded.value = [...listsLoaded.value, listKey(store)];
    }
    // An event asked for this read and may be the last one for long: what another device changed would stay unknown.
    if (transient.has((err as ApiError).code)) {
      retryLater(listRetries, store, (s) => void refreshList(s));
    }
    return "failed";
  }
}

/**
 * restoreSelection selects the conversation the owner had last, once per agent and
 * connection: when its list is first there while the agent is on screen. After that the
 * start screen is his, and nothing takes him away from it. Another agent's list is read
 * for its attention only. Only a fresh row is restored: another one may need the owner by
 * now, and selecting it would count as seen.
 */
function restoreSelection(store: ProfileStore): void {
  if (store !== activeStore.value || restored.has(listKey(store))) {
    return;
  }
  restored.add(listKey(store));
  const conversations = store.conversations.value;
  const last = lastSelected[homeScope(store.profileId)];
  // The phone layout opens on the list; a conversation that needs the owner keeps its Needs-you start.
  if (!store.selected.value && !phone.value && conversations.some((c) => c.id === last) && fresh.get(store)?.has(last) && !unseen(store.profileId, last)) {
    store.selected.value = last;
  }
  // An empty list has nothing to choose from.
  if (phone.value && !conversations.length) {
    startOpen.value = true;
  }
}

/** restoreLoaded does so for an agent whose list was read before it came on screen. */
function restoreLoaded(store: ProfileStore): void {
  if (listsLoaded.value.includes(listKey(store))) {
    restoreSelection(store);
  }
}

export const transient = new Set(["unavailable", "internal", "overloaded"]);
const retryMs = 3000;
const listRetries = new Set<ProfileStore>();
const pinRetries = new Set<ProfileStore>();

/** retryLater runs once more for a store after a pause, unless its connection or agent is gone by then. */
export function retryLater(waiting: Set<ProfileStore>, store: ProfileStore, run: (store: ProfileStore) => void): void {
  if (waiting.has(store)) {
    return;
  }
  waiting.add(store);
  setTimeout(() => {
    waiting.delete(store);
    const profile = profiles.value.find((p) => p.id === store.profileId);
    // A reconnect and a start read the list anyway.
    if (isCurrent(store) && connection.value === "connected" && profile && stateOf(profile) === "running") {
      run(store);
    }
  }, retryMs);
}

/**
 * showOutcomes: the page of a conversation shows how its last run ended, so that
 * and a failed job count as shown while the page is up and the owner can look at
 * it. Replies count once their rows render (Transcript, ChatView).
 */
export function showOutcomes(): () => void {
  return effect(() => {
    const page = pageVisible.value && onScreen.value;
    const listed = page && profileStore(page.profileId).conversations.value.find((c) => c.id === page.conversationId)?.attention;
    if (page && listed && (listed.failed_run || listed.failed_job)) {
      markShown(page.profileId, page.conversationId, { run_id: listed.failed_run, failed_job: listed.failed_job });
    }
  });
}

/** handOverKept hands over the pins kept for a loaded profile once the host says it takes them. */
function handOverKept(store: ProfileStore): void {
  if (info.value?.capabilities.includes("conversation.pin") && listsLoaded.value.includes(listKey(store))) {
    void handOverPins(store.profileId).then((done) => done || retryLater(pinRetries, store, handOverKept));
  }
}

let pickedGeneration = -1;

export async function loadHome(): Promise<void> {
  try {
    const state = await bridge.Home();
    adopt(state.generation);
    home.value = state;
    connection.value = state.connection ?? "";
    if (state.error || !state.home) {
      return;
    }
    // /v1/info answers 503 while no profile runs; the list (with its Start actions) must still show.
    const [list, daemon] = await Promise.all([bridge.Profiles(), bridge.Info().catch(() => null)]);
    if (state.generation !== generation.value) {
      return;
    }
    profiles.value = list.profiles;
    info.value = daemon;
    const known = (id: string | undefined) => !!id && list.profiles.some((p) => p.id === id);
    // A new attach starts on the chosen profile directory, else the last one used; a reconnect keeps the selection.
    const wanted = pickedGeneration === state.generation ? [activeProfileId.value] : [state.profile, rememberedProfile(), activeProfileId.value];
    pickedGeneration = state.generation;
    const pick = wanted.find(known) ?? list.profiles[0]?.id;
    if (pick) {
      activeProfileId.value = pick;
      restoreLoaded(activeStore.value);
    }
    const active = list.profiles.find((p) => p.id === activeProfileId.value);
    refreshOthers();
    if (!active || stateOf(active) === "running") {
      await refreshList(activeStore.value);
    }
  } catch (err) {
    report(null, err);
  }
}

async function loadInfo(): Promise<void> {
  const at = generation.value;
  const daemon = await bridge.Info().catch(() => null);
  if (at === generation.value) {
    info.value = daemon;
    // The lists may have loaded first.
    profiles.value.forEach((p) => handOverKept(profileStore(p.id)));
  }
}

/** Roots and homes found on this machine, offered while the window has no working home. */
export const knownHomes = signal<KnownHome[]>([]);

export async function loadKnownHomes(): Promise<void> {
  try {
    knownHomes.value = await bridge.KnownHomes();
  } catch (err) {
    report(null, err);
  }
}

async function switchHome(choose: () => Promise<HomeState>): Promise<void> {
  try {
    await slots.voice?.end();
    const state = await choose();
    adopt(state.generation);
    home.value = state;
    connection.value = state.connection ?? "";
    if (!state.error) {
      await loadHome();
    }
  } catch (err) {
    report(null, err);
  }
}

export const chooseHome = () => switchHome(bridge.ChooseHome);
export const attachHome = (path: string) => switchHome(() => bridge.AttachHome(path));

let previous: { profileId: string; id: string } | null = null;

const lastKey = "stead.lastConversation.v1";
// The last selected root per home and profile, restored when a profile's list first loads.
const lastSelected: Record<string, string> = (() => {
  try {
    return JSON.parse(readLocal(lastKey) || "{}");
  } catch {
    return {};
  }
})();

/** previousConversation is the root selected before the current one in this profile (⌃Tab). */
export function previousConversation(): string | null {
  const store = activeStore.value;
  return previous?.profileId === store.profileId && previous.id !== store.selected.value ? previous.id : null;
}

export function selectConversation(id: string): void {
  const store = activeStore.value;
  if (store.selected.value && store.selected.value !== id && !isArchive(store.selected.value)) {
    previous = { profileId: store.profileId, id: store.selected.value };
  }
  store.selected.value = id;
  store.childPath.value = [];
  section.value = "conversations";
  startOpen.value = false;
  if (!isArchive(id)) {
    lastSelected[homeScope(store.profileId)] = id;
    writeLocal(lastKey, JSON.stringify(lastSelected));
  }
}

/** onStart: the start screen is on screen, not a conversation or, on a phone, the list. */
export const onStart = (store: ProfileStore) => section.value === "conversations" && !shownConversation(store) && (!phone.value || startOpen.value);

/**
 * startConversation shows the start screen, with the working directory of the
 * conversation it is called from. Called there, it opens the form with a name.
 */
export function startConversation(): void {
  const store = activeStore.value;
  if (onStart(store) && listsLoaded.value.includes(listKey(store))) {
    createOpen.value = true;
    return;
  }
  const current = selectedRoot(store);
  if (current && !isArchive(current.id)) {
    previous = { profileId: store.profileId, id: current.id };
  }
  restored.add(listKey(store)); // the owner has chosen this screen, also before the list is there
  beginStart(store, current?.cwd ?? "");
  store.selected.value = null;
  store.childPath.value = [];
  section.value = "conversations";
  startOpen.value = true;
}

/** selectedRoot is the selected live conversation or the open archive. */
export function selectedRoot(store: ProfileStore): Conversation | undefined {
  const id = store.selected.value;
  return store.conversations.value.find((c) => c.id === id) ?? (id && store.archive.value?.id === id ? store.archive.value : undefined);
}

/** shownConversation is the conversation on screen: the innermost open subagent, else the selected root. */
export function shownConversation(store: ProfileStore): Conversation | undefined {
  const path = store.childPath.value;
  return path.length ? path[path.length - 1] : selectedRoot(store);
}

/** loadArchives fetches the next page of the store's imported history; the list never changes, so it is not refreshed. */
export async function loadArchives(store: ProfileStore): Promise<void> {
  const list = store.archives.value;
  if (list.loading || (list.loaded && !list.next)) {
    return;
  }
  store.archives.value = { ...list, loading: true };
  try {
    const page = await bridge.Conversations(store.profileId, "archive", 0, list.next);
    if (isCurrent(store)) {
      store.archives.value = { rows: [...list.rows, ...page.conversations], next: page.next_cursor ?? "", loaded: true, loading: false };
    }
  } catch (err) {
    if (isCurrent(store)) {
      store.archives.value = list;
    }
    report(store, err);
  }
}

/** showArchive puts an archive conversation of the active profile on screen. */
export function showArchive(store: ProfileStore, conversation: Conversation): void {
  store.archive.value = conversation;
  selectConversation(conversation.id);
}

let opening = 0;

/**
 * openArchive shows archive conversation id of the active profile and unfolds
 * Imported history. A header not in the loaded pages is read from its snapshot;
 * a later open, a profile switch or another selection meanwhile wins. Resolves
 * true only when the archive was selected.
 */
export async function openArchive(id: string): Promise<boolean> {
  if (!isArchive(id)) {
    return false;
  }
  const store = activeStore.value;
  const ticket = ++opening;
  const before = store.selected.value;
  let header = store.archives.value.rows.find((c) => c.id === id) ?? (store.archive.value?.id === id ? store.archive.value : undefined);
  if (!header) {
    try {
      header = (await bridge.Snapshot(store.profileId, id, 1)).conversation;
    } catch (err) {
      report(store, err);
      return false;
    }
    if (ticket !== opening || activeStore.value !== store || store.selected.value !== before) {
      return false;
    }
  }
  showArchive(store, header);
  archivesOpen.value = true;
  return true;
}

/** conversationTitle never shows an id: an unnamed conversation is "Untitled · Nov 26" (spec §4.2). */
export function conversationTitle(c: Conversation, profileId = activeProfileId.value): string {
  // The Resident is the agent itself: it carries the name of the agent that owns it (D7).
  const agent = c.resident && profiles.value.find((p) => p.id === profileId)?.name;
  if (agent) {
    return agent;
  }
  // Slack titles start with raw mentions (<@U0123456789>); the ids say nothing to the owner.
  const title = c.origin === "slack" ? c.title.replace(/<@[A-Z0-9]+>\s*|<@[A-Z0-9]*…?$/g, "").trim() : c.title;
  if (title && c.title !== c.id) {
    return title;
  }
  const at = c.last_activity_at ? new Date(c.last_activity_at) : new Date();
  return `Untitled · ${at.toLocaleDateString("en-US", { month: "short", day: "numeric" })}`;
}

/** runningTitles names the conversations that run, or whose subagents or shells do, for the agent tile and the rest state. */
export function runningTitles(store: ProfileStore): string[] {
  const own = running.value[store.profileId] ?? [];
  const working = workingIn(store);
  const titles = store.conversations.value.filter((c) => own.includes(c.id) || working.has(c.id)).map((c) => conversationTitle(c));
  const unlisted = own.filter((id) => !store.conversations.value.some((c) => c.id === id));
  return [...titles, ...unlisted.map(() => "a conversation")];
}

function childConversation(agent: WorkAgent): Conversation {
  return {
    id: agent.id,
    name: agent.name,
    title: agent.name,
    origin: "child",
    writable: false,
    parent_id: agent.parent_id,
    model: { provider: "", model: agent.model, thinking: agent.thinking },
    active: agent.status === "running",
  };
}

/**
 * openChild shows a subagent's conversation read-only. The tree it was picked
 * from gives the ancestors between the tree root and the child; a tree rooted
 * at an open subagent extends the current path, any other tree starts at its root.
 */
export function openChild(store: ProfileStore, tree: WorkTree, childId: string): void {
  const agents = new Map(tree.agents.map((a) => [a.id, a]));
  const chain: Conversation[] = [];
  for (let a = agents.get(childId); a; a = agents.get(a.parent_id)) {
    chain.unshift(childConversation(a));
  }
  const open = store.childPath.value;
  const at = open.findIndex((c) => c.id === tree.root_id);
  if (at < 0) {
    store.selected.value = tree.root_id;
  }
  store.childPath.value = [...open.slice(0, at + 1), ...chain];
  section.value = "conversations";
  void refreshChild(store);
}

/** refreshChild replaces the placeholder header of the subagent on screen with the daemon's. */
async function refreshChild(store: ProfileStore): Promise<void> {
  const id = store.childPath.value.at(-1)?.id;
  if (!id) {
    return;
  }
  try {
    const snapshot = await bridge.Snapshot(store.profileId, id, 1);
    const path = store.childPath.value;
    if (isCurrent(store) && path.at(-1)?.id === id) {
      store.childPath.value = [...path.slice(0, -1), snapshot.conversation];
    }
  } catch (err) {
    report(store, err);
  }
}

/** childChanged: a run of the subagent on screen started or finished, or its task row changed. */
function childChanged(store: ProfileStore, envelope: Envelope): boolean {
  const id = store.childPath.value.at(-1)?.id;
  const event = envelope.event;
  if (!id || !event) {
    return false;
  }
  if (event.kind === "child.changed") {
    return (event.payload as { child_id?: string } | undefined)?.child_id === id;
  }
  return (event.kind === "run.started" || event.kind === "run.finished") && event.conversation_id === id;
}

/**
 * refreshOthers reads the conversation lists of the other running agents. The
 * tile counts only listed conversations, so an agent's attention needs its list;
 * list-changing events of that agent refresh it again (onEnvelope).
 */
function refreshOthers(): void {
  for (const p of profiles.value) {
    if (p.id !== activeProfileId.value && stateOf(p) === "running") {
      void refreshList(profileStore(p.id));
    }
  }
}

export function switchProfile(id: string): void {
  const from = activeProfileId.value;
  if (id === from) {
    return;
  }
  activeProfileId.value = id;
  const store = activeStore.value;
  // On a phone the start screen was open for the agent before; this one shows its list, if it has one.
  startOpen.value = phone.value && listsLoaded.value.includes(listKey(store)) && !store.conversations.value.length;
  phoneBoardOpen.value = false;
  restoreLoaded(store);
  renameTarget.value = null;
  rememberProfile(id, from);
  void refreshList(activeStore.value);
}

/** listChanged: the event changes a row of the list, which is then read again. */
export function listChanged(envelope: Envelope): boolean {
  const event = envelope.event;
  switch (event?.kind) {
    case "run.started":
    case "run.finished":
    case "resident.changed":
    case "resident.reply":
    case "resync":
      return true;
    case "job.occurred":
      return (event.payload as { status?: string } | undefined)?.status === "failed";
    case "snapshot.invalidate": {
      const sections = (event.payload as { sections?: string[] } | undefined)?.sections ?? [];
      return sections.length === 0 || sections.includes("conversations") || sections.includes("model");
    }
    default:
      return false;
  }
}

/**
 * onEnvelope is the shell's update handler. A reconnect inside one attach
 * keeps every store, so selection and the views on screen stay; the lists are
 * refetched once the stream is back.
 */
export function onEnvelope(envelope: Envelope): void {
  handleEnvelope(envelope);
  if (envelope.generation === generation.value && envelope.event?.kind === "profile.changed") {
    applyProfileChange(envelope.event.payload as Profile);
    // A profile that just became running has a list to load now.
    if ((envelope.event.payload as Profile).state === "running" && !info.value) {
      void loadInfo();
    }
    if ((envelope.event.payload as Profile).state === "running") {
      void refreshList(profileStore((envelope.event.payload as Profile).id));
    }
    return;
  }
  const store = activeStore.value;
  if (envelope.generation !== store.generation) {
    return;
  }
  if (envelope.state === "connected" || envelope.event?.kind === "resync") {
    // Events were missed; what was read before, or is being read, may be old for every agent.
    profiles.value.forEach((p) => invalidateList(profileStore(p.id)));
  }
  if (envelope.state === "connected") {
    void loadHome();
    void refreshChild(store);
    return;
  }
  if (envelope.event && envelope.profile_id && envelope.profile_id !== store.profileId) {
    const other = profiles.value.find((p) => p.id === envelope.profile_id);
    if (other && stateOf(other) === "running" && listChanged(envelope)) {
      void refreshList(profileStore(other.id));
    }
    return;
  }
  if (envelope.event) {
    if (listChanged(envelope)) {
      void refreshList(store);
      if (!envelope.profile_id) {
        refreshOthers();
      }
    }
    if (childChanged(store, envelope)) {
      void refreshChild(store);
    }
  }
}
