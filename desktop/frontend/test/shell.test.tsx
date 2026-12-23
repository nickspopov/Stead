// Shell: navigation keys, side-panel docking, reconnect, inactive-profile
// attention, a conversation read here or elsewhere, the tile sentence and groups. The views of other
// items are stand-ins mounted through the shell slots.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation, Envelope } from "../src/bridge/types";

type Fixture = Record<string, Conversation[]>;

const handlers: ((e: Envelope) => void)[] = [];
let calls: string[] = [];
let lists: Fixture;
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

function fixture(): Fixture {
  return {
    default: [
      conversation("c1", { title: "stead-dev", cwd: "/home/owner/projects/stead", active: true, last_run: { id: "r1", status: "running" } }),
      conversation("c2", { title: "inbox", last_run: { id: "r2", status: "completed" } }),
      conversation("c3", { title: "DM", origin: "slack", writable: true, last_run: { id: "r3", status: "completed" } }),
    ],
    other: [conversation("o1", { title: "other-1", last_run: { id: "or1", status: "completed" } })],
  };
}

function installBridge(gen = 1) {
  handlers.length = 0;
  calls = [];
  const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: gen, profile_id: profile, data: structuredClone(data) });
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Home: () => (calls.push("Home"), Promise.resolve({ home: "/tmp/home", generation: gen, connection: "connected" })),
        Profiles: () => (
          calls.push("Profiles"),
          reply(
            {
              profiles: [
                { id: "default", name: "Stead" },
                { id: "other", name: "Other" },
              ],
            },
            "",
          )
        ),
        Info: () => (calls.push("Info"), reply({ product: "Stead", protocol_version: 2, capabilities: [] }, "")),
        Conversations: (...args: unknown[]) => {
          const p = args[0] as string;
          calls.push(`Conversations:${p}`);
          return reply({ conversations: lists[p] }, p);
        },
        // The host: what was seen is no longer listed, and every client rereads the list.
        Seen: async (p: unknown, id: unknown, report: unknown) => {
          calls.push(`Seen:${id}:${JSON.stringify(report)}`);
          lists[p as string].find((c) => c.id === id)!.attention = {};
          fire(event(p as string, id as string, "snapshot.invalidate", { sections: ["conversations"] }));
          return reply({}, p as string);
        },
      },
    },
  };
}

const fire = (e: Envelope) => handlers.forEach((fn) => fn(e));
const event = (profile: string, conversationId: string, kind: "run.started" | "run.finished" | "message.appended" | "snapshot.invalidate", payload: object): Envelope => ({
  generation: 1,
  profile_id: profile,
  event: { seq: 1, cursor: "x:1", profile_id: profile, conversation_id: conversationId, kind, payload },
});

async function until<T>(fn: () => T | null | undefined | false): Promise<T> {
  for (let i = 0; i < 200; i++) {
    const v = fn();
    if (v) {
      return v;
    }
    await new Promise((r) => setTimeout(r, 5));
  }
  throw new Error("timed out");
}

async function mount(ready = ".conv-row") {
  const { slots } = await import("../src/shell/slots");
  slots.transcript = ({ conversation }) => (
    <div class="stand-in-transcript" style={{ height: "4000px" }}>
      rows of {conversation.id}
    </div>
  );
  slots.composer = () => <textarea class="stand-in-composer" />;
  slots.panel = ({ overlay }) => <aside class="stand-in-panel" data-overlay={String(overlay)} />;
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(ready));
  return root;
}

const row = (root: HTMLElement, id: string) => root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${id}"]`)!;
const conv = (root: HTMLElement, id: string) => row(root, id).closest<HTMLElement>(".conv")!;
const key = (code: string, extra: KeyboardEventInit = {}) =>
  window.dispatchEvent(new KeyboardEvent("keydown", { code, metaKey: true, bubbles: true, cancelable: true, ...extra }));

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  lists = fixture();
  window.innerWidth = 1280;
  installBridge();
});

afterEach(() => {
  vi.useRealTimers();
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

test("⌘1–⌘4 switch pages; ⌘, ⌘N ⌘⌥S ⌘I ⌘K act; no nav leads to a placeholder", async () => {
  const root = await mount();
  const current = () => root.querySelector(".nav-item[aria-current=page] .lbl")?.textContent;
  expect(Array.from(root.querySelectorAll(".nav-item .lbl")).map((e) => e.textContent)).toEqual(["Conversations", "Now", "Memory", "Board"]);
  for (const [i, label] of ["Conversations", "Now", "Memory", "Board"].entries()) {
    key(`Digit${i + 1}`);
    await until(() => current() === label);
    expect(root.textContent).not.toContain("not part of this build");
  }
  key("Digit5");
  await new Promise((r) => setTimeout(r, 10));
  expect(current()).toBe("Board");

  key("Comma");
  await until(() => document.querySelector(".agent-sheet"));
  document.querySelector<HTMLElement>(".agent-sheet")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  await until(() => !document.querySelector(".agent-sheet"));

  key("KeyN");
  await until(() => root.querySelector(".start") && current() === "Conversations");
  key("KeyN");
  await until(() => document.querySelector(".sheet.create"));
  const { createOpen } = await import("../src/shell/state");
  createOpen.value = false;
  await until(() => !document.querySelector(".sheet")); // shortcuts do not act behind a sheet

  key("KeyS", { altKey: true });
  await until(() => !root.querySelector(".sidebar"));
  expect(root.querySelector(".shell")!.getAttribute("data-sidebar")).toBe("hidden");
  key("KeyS", { altKey: true });
  await until(() => root.querySelector(".sidebar"));

  key("Digit1");
  row(root, "c1").click();
  await until(() => root.querySelector(".conversation-pane"));
  key("KeyI");
  await until(() => root.querySelector(".stand-in-panel"));
  const { panelStack } = await import("../src/panel/state");
  expect(panelStack.value).toEqual([{ kind: "details", conversationId: "c1" }]);
  key("KeyI");
  await until(() => !root.querySelector(".stand-in-panel"));

  const { palette } = await import("../src/palette/state");
  key("KeyK");
  await until(() => palette.value);
});

test("the side panel docks from 1240 px and overlays main below", async () => {
  window.innerWidth = 1440;
  const root = await mount();
  row(root, "c1").click();
  await until(() => root.querySelector(".conversation-pane"));
  key("KeyI");
  await until(() => root.querySelector(".panel-col .stand-in-panel"));
  expect(root.querySelector(".shell")!.getAttribute("data-panel")).toBe("docked");
  window.innerWidth = 1100;
  window.dispatchEvent(new Event("resize"));
  await until(() => root.querySelector(".main-col .panel-overlay .stand-in-panel[data-overlay=true]"));
  expect(root.querySelector(".panel-col")).toBeNull();
  root.querySelector<HTMLElement>(".scrim")!.click();
  await until(() => !root.querySelector(".stand-in-panel"));
});

test("with no home the launcher lists the known homes; one click attaches and the folder dialog stays a fallback", async () => {
  installBridge(2);
  let attached = "";
  const connected = () => ({ home: attached, generation: 2, connection: "connected" });
  Object.assign(window.go.main.App, {
    Home: () => Promise.resolve(attached ? connected() : { home: "", generation: 1, error: "no Stead root or agent home directory selected" }),
    KnownHomes: () => Promise.resolve([{ path: "/u/.stead/agents/default" }, { path: "/srv/stead", root: true }]),
    AttachHome: (path: unknown) => (calls.push(`AttachHome:${path}`), (attached = path as string), Promise.resolve(connected())),
  });
  const root = await mount(".known-home");
  const offered = [...root.querySelectorAll<HTMLButtonElement>(".known-home")].map((b) => b.textContent);
  expect(offered).toEqual(["/u/.stead/agents/defaultagent home", "/srv/steadStead root"]);
  expect(root.querySelector(".known-homes")!.textContent).toContain("Choose folder…");
  expect(root.querySelector(".known-homes")!.textContent).toContain("press ⌘⇧. to show hidden folders");
  root.querySelectorAll<HTMLButtonElement>(".known-home")[1].click();
  await until(() => root.querySelector(".conv-row"));
  expect(calls).toContain("AttachHome:/srv/stead");
  expect(root.querySelector(".known-homes")).toBeNull();
});

test("a root whose daemon is down offers its own start command, path shell-quoted", async () => {
  Object.assign(window.go.main.App, {
    Home: () => Promise.resolve({ home: "/u/it's here/.stead", root: true, generation: 1, error: "could not connect to the agent" }),
    KnownHomes: () => Promise.resolve([]),
  });
  const copied: string[] = [];
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: (text: string) => (copied.push(text), Promise.resolve()) } });
  const root = await mount(".known-homes");
  const command = "stead-service start --root '/u/it'\\''s here/.stead'";
  expect(root.querySelector(".empty p")!.textContent).toBe(`Start it with ${command}, then Reconnect.`);
  [...root.querySelectorAll<HTMLButtonElement>(".empty button")].find((b) => b.textContent === "Copy command")!.click();
  expect(copied).toEqual([command]);
});

test("reconnect keeps selection, draft and scroll; the tile says Offline; no banner", async () => {
  const root = await mount();
  row(root, "c1").click();
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".stand-in-composer"));
  const scroller = root.querySelector<HTMLElement>(".transcript-scroll")!;
  area.focus();
  area.value = "draft, do not send";
  area.setSelectionRange(4, 4);
  scroller.scrollTop = 200;
  const compose = () => root.querySelectorAll<HTMLButtonElement>(".sb-bar button")[1];

  calls = [];
  fire({ generation: 1, state: "reconnecting" });
  await until(() => root.querySelector(".tile-state")?.textContent === "Offline");
  expect(root.querySelector(".banner")).toBeNull();
  expect(compose().disabled).toBe(true);

  fire({ generation: 1, state: "connected" });
  await until(() => root.querySelector(".tile-state")?.textContent !== "Offline" && calls.includes("Conversations:default"));
  await new Promise((r) => setTimeout(r, 20));

  expect(root.querySelector(".stand-in-composer")).toBe(area);
  expect(root.querySelector(".transcript-scroll")).toBe(scroller);
  expect({
    focused: document.activeElement === area,
    draft: area.value,
    caret: area.selectionStart,
    scroll: scroller.scrollTop,
    selected: row(root, "c1").getAttribute("aria-selected"),
    newEnabled: !compose().disabled,
  }).toEqual({ focused: true, draft: "draft, do not send", caret: 4, scroll: 200, selected: "true", newEnabled: true });
});

test("an inactive profile with a failed run shows a dot on the tile and no toast", async () => {
  const root = await mount();
  lists.other[0].last_run = { id: "or2", status: "failed" };
  lists.other[0].attention = { failed_run: "or2" };
  fire(event("other", "o1", "run.started", { run_id: "or2" }));
  fire(event("other", "o1", "run.finished", { run_id: "or2", status: "failed" }));
  await until(() => root.querySelector(".tile .dot.new"));
  await new Promise((r) => setTimeout(r, 20));
  expect(root.querySelector("[aria-live]")!.textContent).toBe("");
  expect(root.querySelector('[role="alert"], .toast, .banner')).toBeNull();

  root.querySelector<HTMLButtonElement>(".tile")!.click();
  await until(() => document.querySelector(".pop .mi"));
  const rows = Array.from(document.querySelectorAll(".pop .mi")).map((r) => r.textContent);
  expect(rows.some((r) => r?.includes("Other") && r.includes("needs you"))).toBe(true);

  // The same failure in the active profile moves its row to Needs you and is announced once.
  lists.default[1].last_run = { id: "r4", status: "failed" };
  lists.default[1].attention = { failed_run: "r4" };
  fire(event("default", "c2", "run.started", { run_id: "r4" }));
  fire(event("default", "c2", "run.finished", { run_id: "r4", status: "failed" }));
  await until(() => conv(root, "c2").querySelector(".dot.err"));
  expect(conv(root, "c2").closest(".conv-group")!.getAttribute("aria-label")).toBe("Needs you");
  expect(root.querySelector("[aria-live]")!.textContent).toBe("inbox: run failed");
});

test("opening a failed conversation reports it; one read on another device clears here too", async () => {
  const root = await mount();
  const unread = (id: string) => conv(root, id).classList.contains("unread");
  lists.default[1].attention = { failed_run: "r5" };
  lists.default[0] = { ...lists.default[0], active: false, attention: { reply: { message_id: 8, action_seq: 0 } } };
  fire(event("default", "c2", "run.finished", { run_id: "r5", status: "failed" }));
  await until(() => unread("c2") && unread("c1"));
  row(root, "c2").dispatchEvent(new Event("pointerdown", { bubbles: true }));
  row(root, "c2").click();
  await until(() => !unread("c2"));
  expect(calls.filter((c) => c.startsWith("Seen"))).toEqual(['Seen:c2:{"run_id":"r5"}']);
  expect(unread("c1")).toBe(true);

  lists.default[0].attention = {};
  fire(event("default", "c1", "snapshot.invalidate", { sections: ["conversations"] }));
  await until(() => !unread("c1"));
  expect(localStorage.getItem("stead.attention.v1")).toBeNull();
});

test("a list read that fails once is repeated without another event", async () => {
  const root = await mount();
  const app = window.go.main.App as Record<string, (...args: unknown[]) => Promise<unknown>>;
  const read = app.Conversations;
  let failed = 0;
  app.Conversations = (...args) => (failed++ ? read(...args) : Promise.reject(JSON.stringify({ code: "unavailable", message: "busy", retryable: true })));
  vi.useFakeTimers({ toFake: ["setTimeout"] });
  lists.default[1].attention = { reply: { message_id: 8, action_seq: 0 } };
  fire(event("default", "c2", "snapshot.invalidate", { sections: ["conversations"] }));
  await vi.advanceTimersByTimeAsync(3100);
  vi.useRealTimers();
  await until(() => conv(root, "c2").classList.contains("unread"));
  expect(failed).toBe(2);
});

test("the lead dot: running, needs you, failed, else neutral whatever the last run was", async () => {
  const reply = { reply: { message_id: 8, action_seq: 0 } };
  lists.default = [
    conversation("running", { active: true, attention: { failed_run: "x" } }),
    conversation("reply", { attention: reply }),
    conversation("failed", { attention: { ...reply, failed_run: "x" } }),
    conversation("done", { attention: {}, last_run: { id: "a", status: "completed" } }),
    conversation("seen failure", { attention: {}, last_run: { id: "b", status: "failed" } }),
    conversation("interrupted", { attention: {}, last_run: { id: "c", status: "interrupted" } }),
  ];
  const root = await mount();
  expect(lists.default.map((c) => [c.id, conv(root, c.id).querySelector(".lead .dot")!.className])).toEqual([
    ["running", "dot run"], ["reply", "dot new"], ["failed", "dot err"], ["done", "dot"], ["seen failure", "dot"], ["interrupted", "dot"],
  ]);
  expect(row(root, "failed").getAttribute("aria-label")).toMatch(/· Failed run$/);
  expect(row(root, "reply").getAttribute("aria-label")).toMatch(/· Unread output$/);
});

test("a conversation whose subagents or shells still run is active in the list, on the tile and until it needs you", async () => {
  const { signal } = await import("@preact/signals");
  const { slots } = await import("../src/shell/slots");
  (await import("../src/state/prefs")).setPref("backgroundOpen", true);
  const working = signal(new Set<string>());
  slots.working = () => working.value;
  lists.default = [conversation("quiet"), conversation("answered", { attention: { reply: { message_id: 8, action_seq: 0 } } }), conversation("broken", { attention: { failed_run: "x" } }), conversation("bg", { background: true })];
  const root = await mount();
  const dot = (id: string) => conv(root, id).querySelector(".lead .dot")!.className;
  const groupOf = (id: string) => conv(root, id).closest("[role=group]")!.getAttribute("aria-label");
  const tile = () => root.querySelector(".tile-state")!.getAttribute("aria-label");
  expect([dot("quiet"), groupOf("quiet"), dot("bg")]).toEqual(["dot", "Today", "dot"]);
  expect(tile()).toMatch(/^Idle/);
  working.value = new Set(["quiet", "answered", "broken", "bg"]);
  await until(() => dot("quiet") === "dot run");
  expect(["quiet", "answered", "broken", "bg"].map((id) => [dot(id), groupOf(id)])).toEqual([
    ["dot run", "Active"], ["dot new", "Needs you"], ["dot err", "Needs you"], ["dot run", "Background"],
  ]);
  expect(root.querySelector(".sect-meta")!.textContent).toBe("1 active");
  expect(tile()).toMatch(/^Working in 4 conversations/);
  working.value = new Set();
  await until(() => dot("quiet") === "dot");
  expect(groupOf("quiet")).toBe("Today");
});

test("the agent tile's state sentence", async () => {
  const { stateSentence } = await import("../src/shell/tile");
  const line = (a: Parameters<typeof stateSentence>[0]) => {
    const s = stateSentence(a);
    return s.word + s.rest;
  };
  const base = { online: true, running: [] as string[], subagents: 0, needYou: 0 };
  expect(line(base)).toBe("Idle");
  expect(line({ ...base, needYou: 2 })).toBe("Idle · 2 need you");
  expect(line({ ...base, running: ["UI v2 — design round"] })).toBe("Working in UI v2 — design round");
  expect(line({ ...base, running: ["a", "b"], subagents: 3 })).toBe("Working in 2 conversations · 3 subagents");
  expect(line({ ...base, running: ["a"], subagents: 1 })).toBe("Working in a · 1 subagent");
  expect(line({ ...base, online: false, running: ["a"] })).toBe("Offline");
});

test("the list groups into Needs you · Active · Today · Earlier · Slack (folded)", async () => {
  const root = await mount();
  const { groupConversations } = await import("../src/shell/sidebar");
  const old = new Date(Date.now() - 3 * 86400_000).toISOString();
  const groups = groupConversations("default", [...lists.default, conversation("c4", { title: "old", last_activity_at: old })], null);
  expect(groups.map((g) => [g.label, g.rows.map((c) => c.id)])).toEqual([
    ["Active", ["c1"]],
    ["Today", ["c2"]],
    ["Earlier", ["c4"]],
    ["Slack", ["c3"]],
  ]);
  expect(row(root, "c3")).toBeNull();
  root.querySelector<HTMLButtonElement>(".sect.fold")!.click();
  await until(() => row(root, "c3"));
  expect(root.querySelector(".conv-time")!.textContent).toBe("now");
});

test("on Now no conversation row looks selected; the resizer is keyboard-operable; a wide sidebar+panel overlays", async () => {
  window.innerWidth = 1240;
  const root = await mount();
  row(root, "c1").click();
  await until(() => conv(root, "c1").classList.contains("sel"));
  key("Digit2");
  await until(() => !conv(root, "c1").classList.contains("sel"));
  expect(row(root, "c1").tabIndex).toBe(0);
  key("Digit1");
  await until(() => conv(root, "c1").classList.contains("sel"));

  const { prefs } = await import("../src/state/prefs");
  const sep = root.querySelector<HTMLElement>(".sidebar > .resizer")!;
  expect(sep.tabIndex).toBe(0);
  const before = prefs.value.sidebarWidth;
  sep.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
  expect(prefs.value.sidebarWidth).toBe(before + 8);
  expect(Number((await until(() => root.querySelector(".sidebar > .resizer[aria-valuenow]")))!.getAttribute("aria-valuenow"))).toBe(before + 8);

  const { setPref } = await import("../src/state/prefs");
  const { panelMode } = await import("../src/shell/state");
  key("KeyI");
  await until(() => panelMode.value !== "closed");
  setPref("sidebarWidth", 248);
  setPref("panelWidth", 360);
  expect(panelMode.value).toBe("docked");
  setPref("sidebarWidth", 320);
  setPref("panelWidth", 480);
  expect(panelMode.value).toBe("overlay"); // main would be 1240 - 320 - 480 = 440 < 632
});

test("another agent's line: two separate targets, the list unfolds in place, a row opens its chat", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-12-20T12:00:00.000Z"), toFake: ["Date"] });
  lists.other[0].last_activity_at = new Date().toISOString();
  vi.setSystemTime(Date.parse("2026-12-20T12:00:01.000Z"));
  lists.other.push(conversation("o2", { title: "a very long conversation title that does not fit the narrow sidebar line", last_run: { id: "or3", status: "completed" } }));
  const root = await mount();
  await until(() => calls.includes("Conversations:other"));
  expect(root.querySelector(".attn")).toBeNull();
  expect(root.querySelector(".tile .dot.new")).toBeNull();

  // Subagent conversations of the other agent are not listed and never light it.
  fire(event("other", "child", "run.started", { run_id: "k1" }));
  fire(event("other", "child", "run.finished", { run_id: "k1", status: "completed" }));
  await new Promise((r) => setTimeout(r, 30));
  expect(root.querySelector(".attn")).toBeNull();
  expect(root.querySelector(".tile .dot.new")).toBeNull();

  lists.other[0].attention = { reply: { message_id: 3, action_seq: 0 } };
  fire(event("other", "o1", "run.finished", { run_id: "or1", status: "completed", notice: "reply" }));
  lists.other[1].last_run = { id: "or4", status: "failed" };
  lists.other[1].attention = { failed_run: "or4" };
  fire(event("other", "o2", "run.started", { run_id: "or4" }));
  fire(event("other", "o2", "run.finished", { run_id: "or4", status: "failed" }));
  const line = await until(() => root.querySelector<HTMLElement>(".attn") && root.querySelector(".attn .count")?.textContent === "2" && root.querySelector<HTMLElement>(".attn"));
  expect(root.querySelector(".tile .dot.new")).not.toBeNull();
  const [agent, toggle] = Array.from(line.querySelectorAll<HTMLButtonElement>(".attn-line > button"));
  expect(agent.getAttribute("aria-label")).toBe("Switch to Other");
  expect(toggle.getAttribute("aria-label")).toBe("Other: 2 conversations need you");
  expect(toggle.hasAttribute("aria-controls")).toBe(false);
  expect(toggle.getAttribute("aria-expanded")).toBe("false");

  toggle.click();
  await until(() => toggle.getAttribute("aria-expanded") === "true");
  const list = document.getElementById(toggle.getAttribute("aria-controls")!)!;
  const rows = Array.from(list.querySelectorAll<HTMLButtonElement>(".attn-row"));
  expect(rows.map((r) => r.getAttribute("aria-label"))).toEqual([
    "a very long conversation title that does not fit the narrow sidebar line · Run failed · now",
    "other-1 · New reply · now",
  ]);
  // Unfolding is not reading.
  expect(line.querySelector(".count")!.textContent).toBe("2");

  rows[0].dispatchEvent(new Event("pointerdown", { bubbles: true }));
  rows[0].click();
  const { activeProfileId, activeStore } = await import("../src/state/profile");
  await until(() => activeProfileId.value === "other" && activeStore.value.selected.value === "o2");
  // Only the opened conversation is seen; the switch clears nothing else.
  const { profileAttention, attention } = await import("../src/state/attention");
  await until(() => !attention("other", "o2"));
  expect(attention("other", "o1")).toBe("unread");
  expect(profileAttention("other")).toBe(1);
  expect(root.querySelector(".attn")).toBeNull();
});

test("the agent name switches agents like the menu and clears nothing", async () => {
  const root = await mount();
  await until(() => calls.includes("Conversations:other"));
  lists.other[0].attention = { reply: { message_id: 3, action_seq: 0 } };
  fire(event("other", "o1", "run.finished", { run_id: "or1", status: "completed", notice: "reply" }));
  const agent = await until(() => root.querySelector<HTMLButtonElement>(".attn-agent"));
  agent.click();
  const { activeProfileId } = await import("../src/state/profile");
  await until(() => activeProfileId.value === "other");
  const { attention } = await import("../src/state/attention");
  expect(attention("other", "o1")).toBe("unread");
  // The previous agent has nothing to show.
  expect(root.querySelector(".attn")).toBeNull();
});

test("another agent's list read in the background restores its last conversation only once it is active", async () => {
  let root = await mount();
  await until(() => calls.includes("Conversations:other"));
  let profile = await import("../src/state/profile");
  let data = await import("../src/shell/data");
  data.switchProfile("other");
  await until(() => row(root, "o1"));
  row(root, "o1").click();
  await until(() => profile.activeStore.value.selected.value === "o1");
  data.switchProfile("default");
  await until(() => profile.activeProfileId.value === "default");

  dispose!();
  dispose = null;
  document.body.innerHTML = "";
  vi.resetModules();
  installBridge();
  root = await mount();
  profile = await import("../src/state/profile");
  data = await import("../src/shell/data");
  await until(() => calls.includes("Conversations:other") && data.listsLoaded.value.some((k) => k.endsWith("/other")));
  expect(profile.profileStore("other").selected.value).toBeNull();
  data.switchProfile("other");
  await until(() => profile.activeStore.value.selected.value === "o1");
});
