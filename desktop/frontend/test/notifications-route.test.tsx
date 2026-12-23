// Notification routing: which chat is being read (readingChat) and the click
// that opens a notification's conversation (openNotice).
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";

let lists: Record<string, Conversation[]>;
let hold: Record<string, Promise<void>>;
let dispose: (() => void) | null = null;

const conversation = (id: string, over: Partial<Conversation> = {}): Conversation => ({
  id,
  title: id,
  origin: "local",
  writable: true,
  model: { provider: "fake", model: "echo" },
  active: false,
  last_activity_at: new Date().toISOString(),
  ...over,
});

function installBridge() {
  const reply = (data: unknown, profile = "") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  window.runtime = { EventsOn: () => () => {} };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: "/tmp/root", root: true, generation: 1, connection: "connected" }),
        Profiles: () =>
          reply({
            profiles: [
              { id: "atlas", name: "Atlas", state: "running" },
              { id: "juniper", name: "Juniper", state: "running" },
              { id: "kestrel", name: "Kestrel", state: "stopped" },
            ],
          }),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: [] }),
        Conversations: async (p: unknown) => {
          await hold[p as string];
          return reply({ conversations: lists[p as string] ?? [] }, p as string);
        },
      },
    },
  };
}

async function until<T>(fn: () => T | null | undefined | false): Promise<T> {
  for (let i = 0; i < 200; i++) {
    const v = fn();
    if (v) return v;
    await new Promise((r) => setTimeout(r, 5));
  }
  throw new Error("timed out");
}

async function mount() {
  const { slots } = await import("../src/shell/slots");
  slots.transcript = ({ conversation }) => <div class="stand-in-transcript">{conversation.id}</div>;
  slots.composer = () => <textarea class="stand-in-composer" />;
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

async function load() {
  const root = await mount();
  const { configureTranscriptAPI, transcript } = await import("../src/state/transcript");
  const unused = async () => { throw new Error("stand-in transcript makes no reads"); };
  configureTranscriptAPI(() => ({ snapshot: unused, before: unused, after: unused }));
  transcript("atlas", "a2").loaded.value = true;
  (await import("../src/transcript/resident-chat")).chatStore("atlas", "res").loaded.value = true;
  return {
    root,
    ...(await import("../src/notifications/route")),
    ...(await import("../src/state/profile")),
    ...(await import("../src/shell/state")),
    ...(await import("../src/shell/data")),
    ...(await import("../src/transcript/reading")),
    ...(await import("../src/transcript/resident-mode")),
    ...(await import("../src/transcript/resident-chat")),
    ...(await import("../src/palette/state")),
    ...(await import("../src/voice/controller")),
    signals: await import("@preact/signals"),
  };
}

const at = (profile_id: string, conversation_id: string) => ({ profile_id, conversation_id });

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1440;
  hold = {};
  lists = {
    atlas: [conversation("a1", { title: "draft" }), conversation("a2", { title: "today" }), conversation("res", { title: "Resident", resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } })],
    juniper: [conversation("j1", { title: "notes" }), conversation("j2", { title: "plans" })],
  };
  installBridge();
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

test("readingChat names only a live, uncovered chat following its tail, and an effect follows it", async () => {
  const t = await load();
  const seen: unknown[] = [];
  const stop = t.signals.effect(() => void seen.push(t.readingChat()));
  expect(t.readingChat()).toBeNull();

  t.selectConversation("a2");
  expect(t.readingChat()).toEqual(at("atlas", "a2"));
  t.section.value = "now";
  expect(t.readingChat()).toBeNull();
  t.section.value = "conversations";
  t.settingsOpen.value = true;
  expect(t.readingChat()).toBeNull();
  t.settingsOpen.value = false;
  t.openPalette("all");
  expect(t.readingChat()).toBeNull();
  t.closePalette();

  const rows = (await import("../src/state/transcript")).transcript("atlas", "a2");
  rows.loaded.value = false;
  expect(t.readingChat()).toBeNull();
  rows.loaded.value = true;
  rows.error.value = "failed";
  expect(t.readingChat()).toBeNull();
  rows.error.value = "";

  // Reading older rows (scrolled up, or after a jump) is not reading the newest ones.
  const r = t.reading(t.readingKey("atlas", "a2"));
  r.mode.value = "reading";
  expect(t.readingChat()).toBeNull();
  r.mode.value = "following";
  expect(t.readingChat()).toEqual(at("atlas", "a2"));

  // The Resident counts in Chat only, and not while a quoted original's detached window or a jump is open.
  t.selectConversation("res");
  expect(t.readingChat()).toEqual(at("atlas", "res"));
  t.setResidentView("atlas", "res", "activity");
  expect(t.readingChat()).toBeNull();
  t.setResidentView("atlas", "res", "chat");
  const chat = t.chatStore("atlas", "res");
  chat.detached.value = { items: [], before: "", olderMore: false, after: "", newerMore: true };
  expect(t.readingChat()).toBeNull();
  chat.detached.value = null;
  chat.jumps.value = [{ window: null, at: { state: "following", anchorKey: "", offset: 0, anchorId: 0, newest: 0 } }];
  expect(t.readingChat()).toBeNull();
  chat.jumps.value = [];
  expect(t.readingChat()).toEqual(at("atlas", "res"));

  // Another agent's conversations are never being read while this one is active.
  t.switchProfile("juniper");
  expect(t.readingChat()).toBeNull();

  stop();
  expect(seen.at(-1)).toBeNull();
  expect(seen).toContainEqual(at("atlas", "a2"));
  expect(seen).toContainEqual(at("atlas", "res"));
});

const shownNotice = () => document.querySelector<HTMLElement>(".shell-notice");

test("a click opens the conversation in its agent at its newest rows, the Resident in Chat", async () => {
  const t = await load();
  t.selectConversation("a2");
  await t.openNotice({ generation: 1, ...at("juniper", "j2") });
  expect(t.activeProfileId.value).toBe("juniper");
  expect(t.activeStore.value.selected.value).toBe("j2");
  expect(t.section.value).toBe("conversations");
  expect(t.home.value?.home).toBe("/tmp/root");

  // The Resident read at a quoted original, or in Activity, comes back to Chat's live tail.
  t.switchProfile("atlas");
  t.selectConversation("res");
  const chat = t.chatStore("atlas", "res");
  chat.detached.value = { items: [], before: "", olderMore: false, after: "", newerMore: true };
  chat.jumps.value = [{ window: null, at: { state: "following", anchorKey: "", offset: 0, anchorId: 0, newest: 0 } }];
  t.reading(t.readingKey("atlas", "res")).mode.value = "reading";
  t.setResidentView("atlas", "res", "activity");
  t.section.value = "memory";
  await t.openNotice({ generation: 1, ...at("atlas", "res") });
  expect(t.activeStore.value.selected.value).toBe("res");
  expect(t.residentView("atlas", "res")).toBe("chat");
  expect(chat.detached.value).toBeNull();
  expect(chat.jumps.value).toEqual([]);
  expect(t.readingChat()).toEqual(at("atlas", "res"));

  // The same conversation scrolled up returns to its tail.
  t.selectConversation("a2");
  t.reading(t.readingKey("atlas", "a2")).mode.value = "reading";
  expect(t.readingChat()).toBeNull();
  await t.openNotice({ generation: 1, ...at("atlas", "a2") });
  expect(t.readingChat()).toEqual(at("atlas", "a2"));

  // Returning from another section to the same conversation must not
  // restore an overlay that hides the new reply.
  const { openPanel } = await import("../src/panel/state");
  t.windowWidth.value = 980;
  openPanel({ kind: "context", conversationId: "a2" });
  expect(t.readingChat()).toBeNull();
  t.section.value = "now";
  await t.openNotice({ generation: 1, ...at("atlas", "a2") });
  expect(t.readingChat()).toEqual(at("atlas", "a2"));

  // A conversation newer than the loaded list is found by reloading it.
  lists.atlas = [...lists.atlas, conversation("a9")];
  await t.openNotice({ generation: 1, ...at("atlas", "a9") });
  expect(t.activeStore.value.selected.value).toBe("a9");
  expect(shownNotice()).toBeNull();
});

test("a list that cannot be read does not claim that the conversation is gone; Open tries again", async () => {
  const t = await load();
  const read = window.go.main.App.Conversations;
  window.go.main.App.Conversations = () => Promise.reject(JSON.stringify({ code: "invalid_request", message: "no", retryable: false }));
  await t.openNotice({ generation: 1, ...at("atlas", "a9") });
  const note = await until(shownNotice);
  expect(note.textContent).toContain("could not be read completely");
  window.go.main.App.Conversations = read;
  lists.atlas = [...lists.atlas, conversation("a9")];
  openButton(note).click();
  await until(() => t.activeStore.value.selected.value === "a9");
});

test("stale, gone, stopped and missing targets leave the screen as it was, with a visible notice", async () => {
  const t = await load();
  t.selectConversation("a2");
  const refused = async (text: string) => {
    expect(t.activeProfileId.value).toBe("atlas");
    expect(t.activeStore.value.selected.value).toBe("a2");
    expect((await until(shownNotice)).textContent).toBe(text);
  };
  const gone = "This notification's conversation is no longer available.";
  await t.openNotice({ generation: 0, ...at("juniper", "j1") });
  await refused(gone);
  await t.openNotice({ generation: 1, ...at("gone", "x") });
  await refused(gone);
  await t.openNotice({ generation: 1, ...at("kestrel", "k1") });
  await refused("Kestrel is stopped; start it to open this notification.");
  await t.openNotice({ generation: 1, ...at("juniper", "deleted") });
  await refused(gone);
  shownNotice()!.querySelector<HTMLButtonElement>('[aria-label="Dismiss"]')!.click();
  await until(() => !shownNotice());
});

const openButton = (note: HTMLElement) => Array.from(note.querySelectorAll("button")).find((b) => b.textContent === "Open")!;

test("an open dialog or a voice call that a switch would end holds the click in a notice whose Open checks again", async () => {
  const t = await load();
  t.selectConversation("a2");
  t.createOpen.value = true;
  await until(() => document.querySelector('[aria-modal="true"]'));
  await t.openNotice({ generation: 1, ...at("atlas", "a1") });
  expect(t.activeStore.value.selected.value).toBe("a2");
  expect(t.createOpen.value).toBe(true);
  expect((await until(shownNotice)).textContent).toContain("Atlas · draft: close the open dialog, then Open.");

  await t.openNotice({ generation: 1, ...at("juniper", "j1") });
  expect(t.activeProfileId.value).toBe("atlas");
  const note = await until(shownNotice);
  expect(note.textContent).toContain("Juniper · notes: close the open dialog, then Open.");
  openButton(note).click();
  await new Promise((r) => setTimeout(r, 10));
  expect(t.activeProfileId.value).toBe("atlas");
  t.createOpen.value = false;
  await until(() => !document.querySelector('[aria-modal="true"]'));
  openButton(await until(shownNotice)).click();
  await until(() => t.activeStore.value.selected.value === "j1");
  expect(t.activeProfileId.value).toBe("juniper");
  expect(shownNotice()).toBeNull();

  t.voice.value = { title: "notes", conversationID: "j1", started: Date.now(), phase: "listening", error: "", muted: false, level: 0, tasks: [] };
  // Within the call's agent the call goes on.
  await t.openNotice({ generation: 1, ...at("juniper", "j2") });
  expect(t.activeStore.value.selected.value).toBe("j2");
  expect(t.voice.value?.conversationID).toBe("j1");
  await t.openNotice({ generation: 1, ...at("atlas", "a2") });
  const call = await until(shownNotice);
  expect(call.textContent).toContain("Atlas · today belongs to another agent; end the voice call, then Open.");
  openButton(call).click();
  await new Promise((r) => setTimeout(r, 10));
  expect(t.activeProfileId.value).toBe("juniper");
  expect(t.voice.value?.conversationID).toBe("j1");
  t.voice.value = null;
  openButton(await until(shownNotice)).click();
  await until(() => t.activeProfileId.value === "atlas" && t.activeStore.value.selected.value === "a2");
});

test("while the list loads, a later click wins", async () => {
  const t = await load();
  t.selectConversation("a2");
  let release!: () => void;
  lists.juniper = [...lists.juniper, conversation("j3")];
  hold.juniper = new Promise((r) => (release = r));
  const first = t.openNotice({ generation: 1, ...at("juniper", "j3") });
  const second = t.openNotice({ generation: 1, ...at("juniper", "j2") });
  release();
  await Promise.all([first, second]);
  expect(t.activeProfileId.value).toBe("juniper");
  expect(t.activeStore.value.selected.value).toBe("j2");
});

test("while the list loads, the owner's own navigation wins", async () => {
  const t = await load();
  t.selectConversation("a2");
  let release!: () => void;
  // Another agent's list is loaded at attach; a conversation it does not list yet is read first.
  lists.juniper = [...lists.juniper, conversation("j3")];
  hold.juniper = new Promise((r) => (release = r));
  const late = t.openNotice({ generation: 1, ...at("juniper", "j3") });
  t.selectConversation("a1");
  release();
  await late;
  expect(t.activeProfileId.value).toBe("atlas");
  expect(t.activeStore.value.selected.value).toBe("a1");
  expect(shownNotice()).toBeNull();
});

const last = (profile: string, id: string) => ({ [JSON.stringify(["/tmp/root", profile])]: id });
const finished = (t: Awaited<ReturnType<typeof load>>, conversation_id: string) =>
  t.onEnvelope({ generation: 1, profile_id: "juniper", event: { seq: 1, cursor: "1", profile_id: "juniper", conversation_id, kind: "run.finished", payload: { status: "failed" } } } as never);

test.each([
  ["j2", ""],
  ["j1", "j2"],
])("switching to an agent while its list is read again after a run of %s ended restores %j", async (ended, restored) => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify(last("juniper", "j2")));
  const seen = vi.fn(() => Promise.resolve({ generation: 1, profile_id: "juniper", data: {} }));
  const t = await load();
  window.go.main.App.Seen = seen;
  await until(() => t.profileStore("juniper").conversations.value.length);
  let release!: () => void;
  hold.juniper = new Promise((r) => (release = r));
  finished(t, ended); // before the read it asks for
  lists.juniper = lists.juniper.map((c) => (c.id === ended ? { ...c, attention: { failed_run: "r9" } } : c));
  t.switchProfile("juniper");
  expect(t.activeStore.value.selected.value ?? "").toBe(restored);
  release();
  await until(() => t.activeStore.value.conversations.value.some((c) => c.attention?.failed_run));
  await new Promise((r) => setTimeout(r, 20));
  expect(t.activeStore.value.selected.value ?? "").toBe(restored);
  expect(seen).not.toHaveBeenCalled();
});

test("⌘N before the list is there opens the start screen, not the form, and the last conversation stays closed", async () => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify(last("atlas", "a2")));
  let release!: () => void;
  hold.atlas = new Promise((r) => (release = r));
  const mounting = load();
  const { startConversation } = await import("../src/shell/data");
  const { connection, activeStore } = await import("../src/state/profile");
  await until(() => connection.value === "connected");
  await new Promise((r) => setTimeout(r, 20));
  startConversation();
  release();
  const t = await mounting;
  expect(t.createOpen.value).toBe(false);
  expect(activeStore.value.selected.value).toBeNull();
  expect(t.root.querySelector(".start-composer")).not.toBeNull();
});

test("on a phone the start screen of an empty agent does not cover the list of the next one", async () => {
  const t = await load();
  await until(() => t.profileStore("juniper").conversations.value.length);
  window.innerWidth = 390;
  window.dispatchEvent(new Event("resize"));
  await until(() => t.phone.value);
  t.startOpen.value = true;
  t.switchProfile("juniper");
  expect(t.startOpen.value).toBe(false);
});

const failing = () => (lists.atlas = lists.atlas.map((c) => (c.id === "a2" ? { ...c, attention: { failed_run: "r9" } } : c)));
const envelopes = {
  connected: { generation: 1, state: "connected" },
  resync: { generation: 1, event: { seq: 1, cursor: "1", kind: "resync", payload: {} } },
};

test.each([
  ["connected", "quiet"],
  ["resync", "quiet"],
  ["connected", "failed"],
  ["resync", "failed"],
  ["connected", "unreadable"],
] as const)("%s during the first read: the read after it decides about the last conversation (%s)", async (kind, then) => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify(last("atlas", "a2")));
  const seen = vi.fn(() => Promise.resolve({ generation: 1, profile_id: "atlas", data: {} }));
  window.go.main.App.Seen = seen;
  const read = window.go.main.App.Conversations;
  let first!: () => void;
  let atlas = 0;
  window.go.main.App.Conversations = (p, ...rest) => {
    if (p !== "atlas") return read(p, ...rest);
    const old = structuredClone(lists.atlas);
    if (++atlas === 1) return new Promise((r) => (first = () => r({ generation: 1, profile_id: "atlas", data: { conversations: old } })));
    return then === "unreadable" ? Promise.reject(JSON.stringify({ code: "invalid_request", message: "no", retryable: false })) : read(p, ...rest);
  };
  const mounting = load();
  await until(() => first);
  const { onEnvelope } = await import("../src/shell/data");
  onEnvelope(envelopes[kind] as never);
  if (then === "failed") failing();
  first();
  const t = await mounting;
  await until(() => t.listsLoaded.value.includes("1/atlas"));
  await new Promise((r) => setTimeout(r, 20));
  expect(t.activeStore.value.selected.value).toBe(then === "quiet" ? "a2" : null);
  expect(seen).not.toHaveBeenCalled();
});

test("switching to an agent whose last conversation the read after its run missed shows the start screen", async () => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify(last("juniper", "j2")));
  const seen = vi.fn(() => Promise.resolve({ generation: 1, profile_id: "juniper", data: {} }));
  const t = await load();
  window.go.main.App.Seen = seen;
  await until(() => t.profileStore("juniper").conversations.value.length);
  let release!: () => void;
  let pass = 0;
  const answer = (conversations: Conversation[], next_cursor?: string) => ({ generation: 1, profile_id: "juniper", data: { conversations, next_cursor } });
  const [j1, j2] = lists.juniper;
  window.go.main.App.Conversations = async (_p, _o, _l, cursor) => {
    if (cursor) return answer([]);
    if (++pass === 1) return answer([j1], "p2");
    await new Promise<void>((r) => (release = r));
    return answer([{ ...j2, attention: { failed_run: "r9" } }, j1]);
  };
  finished(t, "j2");
  await until(() => release);
  t.switchProfile("juniper");
  release();
  await until(() => t.activeStore.value.conversations.value[0].attention?.failed_run);
  await new Promise((r) => setTimeout(r, 20));
  expect(t.activeStore.value.selected.value).toBeNull();
  expect(seen).not.toHaveBeenCalled();
});

test("a job that went well does not cost an agent its last conversation", async () => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify(last("juniper", "j2")));
  const t = await load();
  await until(() => t.profileStore("juniper").conversations.value.length);
  t.onEnvelope({ generation: 1, profile_id: "juniper", event: { seq: 1, cursor: "1", profile_id: "juniper", conversation_id: "j2", kind: "job.occurred", payload: { status: "completed" } } } as never);
  t.switchProfile("juniper");
  expect(t.activeStore.value.selected.value).toBe("j2");
});
