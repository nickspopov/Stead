// Everyday navigation: agent shortcuts (⌃⇧Tab, ⌥⌘1–9) with the voice guard,
// ⌘0 for the Resident, pins (⇧⌘P) on the host, the Resident and
// Pinned groups, ⇧⌘A on the Resident, the last conversation per agent, and
// their discoverability in the agent menu and ⌘K.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation, Envelope } from "../src/bridge/types";

const handlers: ((e: Envelope) => void)[] = [];
let lists: Record<string, Conversation[]>;
let homePath: string;
let capabilities: string[];
let imports: [string, string[]][];
let importFails: boolean;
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

const old = new Date(Date.now() - 3 * 86400_000).toISOString();

function fixture(): Record<string, Conversation[]> {
  return {
    atlas: [
      conversation("a1", { title: "running", active: true }),
      conversation("a2", { title: "today" }),
      conversation("res", { title: "Resident", resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }),
      conversation("a3", { title: "older", last_activity_at: old }),
      conversation("a4", { title: "DM", origin: "slack" }),
    ],
    juniper: [conversation("j1", { title: "notes" }), conversation("j2", { title: "plans" })],
  };
}

/** pin is the host's side: a pin goes last. */
function pin(profile: string, id: string, on: boolean) {
  const last = Math.max(0, ...lists[profile].map((c) => c.pinned ?? 0));
  lists[profile] = lists[profile].map((c) => (c.id === id ? { ...c, pinned: on ? last + 1 : undefined } : c));
}

function installBridge() {
  handlers.length = 0;
  const reply = (data: unknown, profile = "") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: homePath, root: true, generation: 1, connection: "connected" }),
        Profiles: () =>
          reply({
            profiles: [
              { id: "atlas", name: "Atlas", state: "running" },
              { id: "juniper", name: "Juniper", state: "running" },
            ],
          }),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities }),
        Conversations: (p: unknown) => reply({ conversations: lists[p as string] ?? [] }, p as string),
        PinConversation: (p: unknown, _request: unknown, id: unknown, pinned: unknown) => {
          pin(p as string, id as string, pinned as boolean);
          return reply({ status: "settled" }, p as string);
        },
        ImportPins: (p: unknown, ids: unknown) => {
          imports.push([p as string, ids as string[]]);
          if (importFails) return Promise.reject(JSON.stringify({ code: "unavailable", message: "gone", retryable: true }));
          (ids as string[]).forEach((id) => pin(p as string, id, true));
          return reply({}, p as string);
        },
      },
    },
  };
}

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

const tick = () => new Promise((r) => setTimeout(r, 10));

async function mount() {
  const { slots } = await import("../src/shell/slots");
  slots.transcript = ({ conversation }) => (
    <div class="stand-in-transcript">
      {[0, 1, 2, 3, 4, 5, 6, 7].map((i) => (
        <div key={i} data-key={`m:${i}`} data-id={i}>
          row {i} of {conversation.id}
        </div>
      ))}
    </div>
  );
  slots.composer = () => <textarea class="stand-in-composer" />;
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

/** bootApp starts the whole app (real transcript, composer, palette); bridge calls this file does not stub fail. */
async function bootApp() {
  const base = window.go.main.App as Record<string, (...args: unknown[]) => Promise<unknown>>;
  const unavailable = () => Promise.reject(JSON.stringify({ code: "unavailable", message: "not in this test", retryable: false }));
  window.go = { main: { App: new Proxy(base, { get: (t, name: string) => t[name] ?? unavailable }) } };
  const { boot } = await import("../src/main");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = boot(root);
  await until(() => row(root, "a2"));
  return root;
}

async function remount() {
  dispose?.();
  document.body.innerHTML = "";
  vi.resetModules();
  installBridge();
  return mount();
}

const key = (code: string, extra: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent("keydown", { code, metaKey: true, bubbles: true, cancelable: true, ...extra });
  window.dispatchEvent(e);
  return e.defaultPrevented;
};
const agentKey = (n: number) => key(`Digit${n}`, { altKey: true });
const previousAgent = () => key("Tab", { metaKey: false, ctrlKey: true, shiftKey: true });
const groups = (root: HTMLElement): [string | null, (string | undefined)[]][] =>
  Array.from(root.querySelectorAll<HTMLElement>(".conv-list .conv-group")).map((g) => [g.getAttribute("aria-label"), Array.from(g.querySelectorAll<HTMLElement>(".conv-row")).map((r) => r.dataset.id)]);
const row = (root: HTMLElement, id: string) => root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${id}"]`)!;

async function state() {
  const profile = await import("../src/state/profile");
  const shell = await import("../src/shell/state");
  return { ...profile, ...shell };
}

async function select(root: HTMLElement, id: string) {
  row(root, id).click();
  const { activeStore } = await state();
  await until(() => activeStore.value.selected.value === id && root.querySelector(".conversation-pane"));
}

beforeEach(() => {
  vi.resetModules();
  vi.restoreAllMocks();
  localStorage.clear();
  window.innerWidth = 1280;
  homePath = "/tmp/root";
  lists = fixture();
  capabilities = ["conversation.pin"];
  imports = [];
  importFails = false;
  installBridge();
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

test("the Resident leads with the agent's name and mark; pinned rows keep pin order whatever runs", async () => {
  const root = await mount();
  expect(groups(root)[0]).toEqual(["Resident", ["res"]]);
  const resident = row(root, "res");
  expect(resident.textContent).toBe("Atlas");
  expect(resident.querySelector(".mk")).not.toBeNull();
  expect(root.querySelector(".conv-group[aria-label=Resident] .sect")).toBeNull();

  await select(root, "a3");
  expect(key("KeyP", { shiftKey: true })).toBe(true);
  await select(root, "a2");
  key("KeyP", { shiftKey: true });
  const { announcement, activeStore } = await state();
  await until(() => announcement.value === "Pinned today");
  await until(() => groups(root)[1]?.[0] === "Pinned");
  expect(groups(root)).toEqual([
    ["Resident", ["res"]],
    ["Pinned", ["a3", "a2"]],
    ["Active", ["a1"]],
    ["Slack", []],
  ]);

  // A pinned row that starts running, or a Resident that runs, stays where it is.
  lists.atlas = lists.atlas.map((c) => (c.id === "a2" || c.id === "res" ? { ...c, active: true } : c.id === "a1" ? { ...c, active: false } : c));
  handlers.forEach((fn) => fn({ generation: 1, profile_id: "atlas", event: { seq: 2, cursor: "x:2", profile_id: "atlas", conversation_id: "a2", kind: "run.started", payload: {} } }));
  await until(() => activeStore.value.conversations.value.find((c) => c.id === "a2")?.active);
  await tick();
  expect(groups(root)).toEqual([
    ["Resident", ["res"]],
    ["Pinned", ["a3", "a2"]],
    ["Today", ["a1"]],
    ["Slack", []],
  ]);
  expect(row(root, "res").querySelector(".mk.running")).not.toBeNull();

  // ⌥⌘↓ walks the rendered order once, the folded Slack group last; no row twice.
  await select(root, "res");
  const walked = ["res"];
  for (let i = 0; i < 6; i++) {
    key("ArrowDown", { altKey: true });
    walked.push(activeStore.value.selected.value!);
  }
  expect(walked).toEqual(["res", "a3", "a2", "a1", "a4", "a4", "a4"]);

  // Unpin from the row menu, which names the shortcut.
  root.querySelector<HTMLButtonElement>('.conv-row[data-id="a3"] ~ .conv-trail .conv-more')!.click();
  const item = await until(() => Array.from(document.querySelectorAll<HTMLElement>(".pop .mi")).find((m) => m.textContent?.startsWith("Unpin")));
  expect(item.textContent).toContain("⇧⌘P");
  item.click();
  await until(() => groups(root)[1]?.[1].length === 1);
  expect(groups(root)[1]).toEqual(["Pinned", ["a2"]]);
});

test("the Resident is not pinnable and has no Rename; the page header shows the agent name", async () => {
  const root = await mount();
  await select(root, "res");
  expect(root.querySelector(".page-h h1")!.textContent).toBe("Atlas");
  const { conversationTitle } = await import("../src/shell/data");
  expect(conversationTitle(lists.atlas[2], "juniper")).toBe("Juniper");
  key("KeyP", { shiftKey: true });
  const { announcement } = await state();
  expect(announcement.value).toBe("The Resident is always first");
  expect(groups(root).map((g) => g[0])).not.toContain("Pinned");
  root.querySelector<HTMLButtonElement>('.conversation-pane [aria-label="Conversation"]')!.click();
  const labels = await until(() => {
    const items = Array.from(document.querySelectorAll(".pop .mi")).map((m) => m.textContent ?? "");
    return items.length ? items : null;
  });
  expect(labels.some((l) => l.startsWith("Pin") || l.startsWith("Rename"))).toBe(false);
});

test("pins this page kept go to the host once and are then deleted; another home's stay", async () => {
  const mine = JSON.stringify(["/tmp/root", "atlas"]);
  const empty = JSON.stringify(["/tmp/root", "juniper"]);
  const other = JSON.stringify(["/tmp/other-root", "atlas"]);
  localStorage.setItem("stead.pins.v1", JSON.stringify({ [mine]: ["a3", "gone", "a2"], [empty]: [], [other]: ["x"] }));
  importFails = true;
  let root = await mount();
  await until(() => imports.length === 1);
  await tick();
  expect(Object.keys(JSON.parse(localStorage.getItem("stead.pins.v1")!))).toContain(mine);

  importFails = false;
  const changed = () => handlers.forEach((fn) => fn({ generation: 1, profile_id: "atlas", event: { seq: 2, cursor: "x:2", profile_id: "atlas", conversation_id: "", kind: "snapshot.invalidate", payload: { sections: ["conversations"] } } }));
  changed();
  await until(() => imports.length === 2);
  await tick();
  changed(); // the host announces what it took over
  await until(() => groups(root)[1]?.[0] === "Pinned");
  expect(groups(root)[1]).toEqual(["Pinned", ["a3", "a2"]]);
  expect(imports[1]).toEqual(["atlas", ["a3", "gone", "a2"]]);
  expect(JSON.parse(localStorage.getItem("stead.pins.v1")!)).toEqual({ [other]: ["x"] });

  homePath = "/tmp/other-root";
  root = await remount();
  await until(() => imports.length === 3 && localStorage.getItem("stead.pins.v1") === null);
  expect(imports[2]).toEqual(["atlas", ["x"]]);
});

test("a pin that a tab of the old version adds during the hand-over is handed over too", async () => {
  const mine = JSON.stringify(["/tmp/root", "atlas"]);
  localStorage.setItem("stead.pins.v1", JSON.stringify({ [mine]: ["a3"] }));
  const app = window.go.main.App as Record<string, (...args: unknown[]) => Promise<unknown>>;
  const take = app.ImportPins;
  app.ImportPins = (p, ids) => {
    if (!imports.length) localStorage.setItem("stead.pins.v1", JSON.stringify({ [mine]: ["a3", "a2"] }));
    return take(p, ids);
  };
  await mount();
  await until(() => localStorage.getItem("stead.pins.v1") === null);
  expect(imports).toEqual([["atlas", ["a3"]], ["atlas", ["a3", "a2"]]]);
});

test("a pin changed on another device moves the row here; an older host has no pins and keeps ours", async () => {
  let root = await mount();
  pin("atlas", "a3", true);
  handlers.forEach((fn) => fn({ generation: 1, profile_id: "atlas", event: { seq: 2, cursor: "x:2", profile_id: "atlas", conversation_id: "a3", kind: "snapshot.invalidate", payload: { sections: ["conversations"] } } }));
  await until(() => groups(root)[1]?.[0] === "Pinned");
  agentKey(2);
  await until(() => row(root, "j1"));
  expect(groups(root).map((g) => g[0])).not.toContain("Pinned");

  capabilities = [];
  localStorage.clear();
  localStorage.setItem("stead.pins.v1", JSON.stringify({ [JSON.stringify(["/tmp/root", "atlas"])]: ["a2"] }));
  root = await remount();
  await select(root, "a2");
  key("KeyP", { shiftKey: true });
  const { announcement } = await state();
  expect(announcement.value).toBe("Pins need a newer host.");
  expect([imports, localStorage.getItem("stead.pins.v1") !== null]).toEqual([[], true]);
});

test("⌥⌘N and ⌃⇧Tab switch agents and each returns to its last conversation", async () => {
  const root = await mount();
  const { activeProfileId, activeStore } = await state();
  await select(root, "a2");
  expect(agentKey(2)).toBe(true);
  await until(() => row(root, "j1"));
  await select(root, "j2");
  previousAgent();
  await until(() => activeProfileId.value === "atlas" && row(root, "a2"));
  expect(activeStore.value.selected.value).toBe("a2");
  previousAgent();
  await until(() => activeProfileId.value === "juniper");
  expect(activeStore.value.selected.value).toBe("j2");
  // The previous agent outlives a restart.
  dispose!();
  dispose = null;
  vi.resetModules();
  const agents = await import("../src/shell/agents");
  const profile = await import("../src/state/profile");
  profile.profiles.value = [
    { id: "atlas", name: "Atlas" },
    { id: "juniper", name: "Juniper" },
  ];
  profile.activeProfileId.value = "juniper";
  profile.home.value = { home: homePath, root: true, generation: 1, connection: "connected" };
  expect(agents.previousProfile()?.id).toBe("atlas");

  // Out of range, and the active agent itself, do nothing.
  const again = await remount();
  const s = await state();
  expect(agentKey(9)).toBe(false);
  agentKey(2);
  await tick();
  expect(s.activeProfileId.value).toBe("juniper");
  expect(again.querySelector(".conv-row")).not.toBeNull();
});

test("the last conversation per agent returns after a restart only while it exists", async () => {
  let root = await mount();
  await select(root, "a3");
  agentKey(2);
  await until(() => row(root, "j1"));
  await select(root, "j1");
  root = await remount();
  let s = await state();
  await until(() => s.activeStore.value.selected.value === "j1");
  agentKey(1);
  await until(() => s.activeStore.value.selected.value === "a3");

  // The phone layout opens on the list.
  window.innerWidth = 500;
  root = await remount();
  s = await state();
  await tick();
  expect(s.activeStore.value.selected.value).toBeNull();
  window.innerWidth = 1280;

  lists.atlas = lists.atlas.filter((c) => c.id !== "a3");
  agentKey(2);
  root = await remount();
  s = await state();
  agentKey(1);
  await until(() => row(root, "a1"));
  await tick();
  expect(s.activeStore.value.selected.value).toBeNull();
});

test("⌘0 opens the Resident; without one it says so and opens no sheet", async () => {
  const root = await mount();
  const { activeStore, announcement } = await state();
  await select(root, "a1");
  expect(key("Digit0")).toBe(true);
  expect(activeStore.value.selected.value).toBe("res");
  agentKey(2);
  await until(() => row(root, "j1"));
  await select(root, "j1");
  key("Digit0");
  expect(announcement.value).toBe("No Resident for Juniper");
  expect(activeStore.value.selected.value).toBe("j1");
  const { residentSheet } = await import("../src/resident/open");
  expect(residentSheet.value).toBeNull();
  expect(document.querySelector(".sheet")).toBeNull();
});

test("⇧⌘A switches Chat and Activity on the Resident only", async () => {
  const root = await mount();
  const { residentView } = await import("../src/transcript/resident-mode");
  await select(root, "res");
  expect(key("KeyA", { shiftKey: true })).toBe(true);
  expect(residentView("atlas", "res")).toBe("activity");
  key("KeyA", { shiftKey: true });
  expect(residentView("atlas", "res")).toBe("chat");
  await select(root, "a2");
  expect(key("KeyA", { shiftKey: true })).toBe(false);
  expect(residentView("atlas", "res")).toBe("chat");
});

test("no navigation shortcut acts behind a sheet; a live voice call keeps the agent", async () => {
  const root = await mount();
  const { activeProfileId, activeStore, announcement, createOpen } = await state();
  await select(root, "a2");
  createOpen.value = true;
  await until(() => document.querySelector(".sheet"));
  for (const act of [() => agentKey(2), previousAgent, () => key("Digit0"), () => key("KeyP", { shiftKey: true })]) {
    expect(act()).toBe(false);
  }
  expect([activeProfileId.value, activeStore.value.selected.value]).toEqual(["atlas", "a2"]);
  createOpen.value = false;
  await until(() => !document.querySelector(".sheet"));

  const { voice } = await import("../src/voice/controller");
  voice.value = { title: "today", conversationID: "a2", started: Date.now(), phase: "listening", error: "", muted: false, level: 0, tasks: [] };
  agentKey(2);
  expect(activeProfileId.value).toBe("atlas");
  expect(announcement.value).toBe("End the voice call to switch agents; switching from the agent menu ends the call.");
  voice.value = null;
  agentKey(2);
  expect(activeProfileId.value).toBe("juniper");
});

test("no navigation shortcut acts behind the open palette; ⌘K still closes it", async () => {
  const root = await bootApp();
  const { activeProfileId, activeStore } = await state();
  await select(root, "res");
  const { residentView } = await import("../src/transcript/resident-mode");
  const input = () => document.querySelector<HTMLInputElement>(".palette input");
  const press = (code: string, extra: KeyboardEventInit = {}) => {
    const e = new KeyboardEvent("keydown", { code, metaKey: true, bubbles: true, cancelable: true, ...extra });
    document.activeElement!.dispatchEvent(e);
    return e.defaultPrevented;
  };
  press("KeyK");
  await until(() => input() === document.activeElement);
  const keys: [string, KeyboardEventInit?][] = [["Digit2", { altKey: true }], ["Tab", { metaKey: false, ctrlKey: true, shiftKey: true }], ["Digit0"], ["KeyP", { shiftKey: true }], ["KeyA", { shiftKey: true }], ["ArrowDown", { altKey: true }]];
  for (const [code, extra] of keys) {
    expect(press(code, extra)).toBe(false);
  }
  await tick();
  expect([activeProfileId.value, activeStore.value.selected.value, residentView("atlas", "res"), groups(root).some(([name]) => name === "Pinned")]).toEqual(["atlas", "res", "chat", false]);
  expect(input()).toBe(document.activeElement);
  expect(press("KeyK")).toBe(true);
  await until(() => !input());
});

test("scroll comes back after another agent or conversation", async () => {
  const root = await mount();
  // Rows sit 100 px apart inside the scroller (jsdom has no layout).
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    const id = (this as HTMLElement).dataset?.id;
    const top = id === undefined ? 0 : Number(id) * 100 - (this.closest(".transcript-scroll")?.scrollTop ?? 0);
    return { top, bottom: top + 100 } as DOMRect;
  });
  const { reading, readingKey, savedReading } = await import("../src/transcript/reading");
  const key2 = readingKey("atlas", "a2");
  await select(root, "a2");
  const scroller = root.querySelector<HTMLElement>(".transcript-scroll")!;
  scroller.scrollTop = 250;
  scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -50 }));
  expect(reading(key2).mode.value).toBe("reading");

  for (const away of [() => agentKey(2), () => select(root, "a3")]) {
    await away();
    await tick();
    expect(savedReading(key2)).toMatchObject({ state: "reading", anchorKey: "m:2", anchorId: 2 });
    if (row(root, "j1")) {
      previousAgent();
    }
    await until(() => row(root, "a2"));
    await select(root, "a2");
    await tick();
    expect(reading(key2).mode.value).toBe("reading");
    expect(root.querySelector<HTMLElement>(".transcript-scroll")!.scrollTop).toBe(250);
  }
});

test("a draft in the real composer returns after another agent and after another conversation", async () => {
  const root = await bootApp();
  const area = () => root.querySelector<HTMLTextAreaElement>(".composer textarea");
  await select(root, "a2");
  const typed = await until(area);
  typed.value = "half a thought";
  typed.dispatchEvent(new Event("input", { bubbles: true }));

  agentKey(2);
  await until(() => row(root, "j1"));
  previousAgent();
  await until(() => area()?.value === "half a thought");
  await select(root, "a3");
  await until(() => area()?.value === "");
  await select(root, "a2");
  await until(() => area()?.value === "half a thought");
});

test("without any localStorage the app boots and navigation, pins and Chat/Activity work for the session", async () => {
  for (const name of ["getItem", "setItem", "removeItem"] as const) {
    vi.spyOn(Storage.prototype, name).mockImplementation(() => {
      throw new DOMException("storage full", "QuotaExceededError");
    });
  }
  const root = await bootApp();
  const { activeProfileId, activeStore } = await state();
  await select(root, "a2");
  key("KeyP", { shiftKey: true });
  await until(() => groups(root)[1]?.[0] === "Pinned");
  agentKey(2);
  await until(() => activeProfileId.value === "juniper" && row(root, "j1"));
  previousAgent();
  await until(() => activeProfileId.value === "atlas" && row(root, "a2"));
  expect(activeStore.value.selected.value).toBe("a2");
  expect(groups(root)[1]).toEqual(["Pinned", ["a2"]]);
  key("Digit0");
  const view = () => root.querySelector('.chat-mode [aria-checked="true"]')?.textContent;
  await until(() => view() === "Chat");
  key("KeyA", { shiftKey: true });
  await until(() => view() === "Activity");
  key("KeyA", { shiftKey: true });
  await until(() => view() === "Chat");
});

test("the agent menu and ⌘K name the shortcuts", async () => {
  const root = await mount();
  root.querySelector<HTMLButtonElement>(".tile")!.click();
  const items = await until(() => {
    const m = Array.from(document.querySelectorAll(".pop .mi")).map((r) => r.textContent ?? "");
    return m.length ? m : null;
  });
  expect(items.find((r) => r.includes("Atlas"))).toContain("⌥⌘1");
  expect(items.find((r) => r.includes("Juniper"))).toContain("⌥⌘2");
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));

  const { registerCommands } = await import("../src/commands/registry");
  const off = registerCommands();
  const { commandEntries, localEntries } = await import("../src/palette/palette");
  const { activeStore } = await state();
  const entry = (q: string) => commandEntries(q, undefined)[0];
  expect([entry("Previous agent").hint, entry("Previous agent").disabled]).toEqual(["⌃⇧Tab", "No previous agent"]);
  expect([entry("Open Resident").hint, entry("Open Resident").disabled]).toEqual(["⌘0", undefined]);
  expect([entry("Pin or unpin").hint, entry("Pin or unpin").disabled]).toEqual(["⇧⌘P", "Open a conversation first"]);
  expect([entry("Switch Chat").hint, entry("Switch Chat").disabled]).toEqual(["⇧⌘A", "Open the Resident first"]);
  const juniper = localEntries("Juniper", activeStore.value, undefined).find((e) => e.key === "profile:juniper");
  expect(juniper?.hint).toBe("⌥⌘2");
  off();
});
