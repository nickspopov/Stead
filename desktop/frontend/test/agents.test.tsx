// The desktop on a host root. The switcher always lists the profiles
// with their states, a profile directory selects that profile, New agent
// creates and switches, the Agent sheet runs the lifecycle, and profile.changed
// events keep the list current.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Envelope, HomeState, Profile } from "../src/bridge/types";

const handlers: ((e: Envelope) => void)[] = [];
let calls: unknown[][];
let profiles: Profile[];
let home: HomeState;
let dispose: (() => void) | null = null;

const reply = (data: unknown, profile = "") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

function installBridge() {
  handlers.length = 0;
  calls = [];
  const record =
    (name: string, answer: (...args: any[]) => Promise<unknown>) =>
    (...args: unknown[]) => (calls.push([name, ...args]), answer(...args));
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve(home),
        Profiles: () => reply({ profiles }),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: [] }),
        Models: () => reply({ models: [{ provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5" }] }),
        Conversations: record("Conversations", (p: string) =>
          profiles.find((x) => x.id === p)?.state === "failed"
            ? Promise.reject(JSON.stringify({ code: "profile_unavailable", message: `profile ${p} is failed`, retryable: false }))
            : reply({ conversations: [] }, p),
        ),
        CreateProfile: record("CreateProfile", (id: string, name: string) => {
          const created: Profile = { id, name, state: "starting" };
          profiles = [...profiles, created];
          return reply(created);
        }),
        RenameProfile: record("RenameProfile", (id: string, name: string) => reply({ id, name })),
        ProfileLifecycle: record("ProfileLifecycle", (id: string, action: string) => {
          profiles = profiles.map((p) => (p.id === id ? { ...p, state: action === "stop" ? "stopped" : "running", error: undefined } : p));
          return reply(profiles.find((p) => p.id === id));
        }),
        ArchiveProfile: record("ArchiveProfile", (id: string) => ((profiles = profiles.filter((p) => p.id !== id)), reply({ id, archive: `${id}-x` }))),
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

async function mount(ready: () => unknown = () => calls.some((c) => c[0] === "Conversations")) {
  const { installAgent } = await import("../src/agent/index");
  installAgent();
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(ready);
  return root;
}

async function menuRows(root: HTMLElement): Promise<string[]> {
  root.querySelector<HTMLButtonElement>(".tile")!.click();
  await until(() => document.querySelector(".pop .mi"));
  return Array.from(document.querySelectorAll(".pop .mi")).map((r) => r.textContent ?? "");
}

const input = (el: Element | null, value: string) => {
  (el as HTMLInputElement).value = value;
  el!.dispatchEvent(new Event("input", { bubbles: true }));
};

const button = (text: string) => until(() => Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === text));

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  home = { home: "/tmp/root", root: true, generation: 1, connection: "connected" };
  profiles = [
    { id: "default", name: "Stead", state: "running", slack: { configured: true, connected: true } },
    { id: "kira", name: "Kira", state: "running", slack: { configured: true, connected: false, error: "invalid_auth" } },
    { id: "scout", name: "Scout", state: "failed", error: "compose: bridge exited 1" },
  ];
  installBridge();
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

test("a single-home daemon still lists its one profile and offers no New agent", async () => {
  home = { home: "/tmp/home", generation: 1, connection: "connected" };
  profiles = [{ id: "default", name: "Stead" }];
  const root = await mount();
  const rows = await menuRows(root);
  expect(rows.some((r) => r.includes("Stead"))).toBe(true);
  expect(rows.some((r) => r.includes("New agent"))).toBe(false);
  expect(root.querySelector(".profile-notice")).toBeNull();
});

test("the switcher shows states and Slack errors; a failed profile says why and offers Start", async () => {
  const root = await mount();
  const rows = await menuRows(root);
  expect(rows.find((r) => r.includes("Kira"))).toContain("Slack error");
  expect(rows.find((r) => r.includes("Scout"))).toContain("failed");
  expect(rows.some((r) => r.includes("New agent…"))).toBe(true);

  Array.from(document.querySelectorAll<HTMLElement>(".pop .mi"))
    .find((r) => r.textContent?.includes("Scout"))!
    .click();
  const notice = await until(() => root.querySelector(".profile-notice"));
  expect(notice.textContent).toContain("Scout failed: compose: bridge exited 1");
  expect(root.querySelector(".tile")!.textContent).toContain("Failed");
  expect(JSON.parse(localStorage.getItem("stead.agents.v1")!)[home.home].active).toBe("scout");
  (await button("Start Scout")).click();
  await until(() => !root.querySelector(".profile-notice"));
  expect(calls).toContainEqual(["ProfileLifecycle", "scout", "start"]);
});

test("a profile directory chosen as home selects that profile first", async () => {
  home = { ...home, profile: "kira" };
  const root = await mount();
  await until(() => root.querySelector(".tile")!.textContent?.includes("Kira"));
  expect(calls).toContainEqual(["Conversations", "kira", "", 0, ""]);
});

test("New agent derives the id, copies human.md by default, creates and switches", async () => {
  const root = await mount();
  const { newAgentOpen } = await import("../src/shell/agents");
  newAgentOpen.value = true;
  let sheet = await until(() => document.querySelector(".new-agent"));
  const [name, id, role] = Array.from(sheet.querySelectorAll("input:not([type=checkbox])"));
  input(name, "Kira");
  await until(() => (id as HTMLInputElement).value === "kira");
  expect(sheet.textContent).toContain("An agent with id kira exists.");
  input(name, "Research Bot");
  input(role, "Reads papers");
  await until(() => (id as HTMLInputElement).value === "research-bot");
  // Closing the sheet (a phone Back) keeps the unsent form.
  newAgentOpen.value = false;
  await until(() => !document.querySelector(".new-agent"));
  newAgentOpen.value = true;
  sheet = await until(() => document.querySelector(".new-agent"));
  expect(Array.from(sheet.querySelectorAll<HTMLInputElement>("input:not([type=checkbox])")).map((e) => e.value)).toEqual(["Research Bot", "research-bot", "Reads papers"]);
  expect((sheet.querySelector("input[type=checkbox]") as HTMLInputElement).checked).toBe(true);
  (await button("Create")).click();
  await until(() => !document.querySelector(".new-agent"));
  expect(calls).toContainEqual(["CreateProfile", "research-bot", "Research Bot", "Reads papers", "", true]);
  await until(() => root.querySelector(".tile")!.textContent?.includes("Research Bot"));
});

test("the Agent sheet stops, renames and archives; default cannot be archived", async () => {
  const root = await mount();
  const { agentOpen } = await import("../src/shell/state");
  agentOpen.value = true;
  await until(() => document.querySelector(".agent-sheet [aria-label=Lifecycle]"));
  expect(document.querySelector(".agent-sheet")!.textContent).toContain("The default agent cannot be archived.");
  expect(document.querySelector(".agent-sheet")!.textContent).toContain("stead agent slack default set-tokens");
  agentOpen.value = false;

  const { switchProfile } = await import("../src/shell/data");
  switchProfile("kira");
  agentOpen.value = true;
  const sheet = await until(() => document.querySelector(".agent-sheet"));
  await until(() => sheet.textContent?.includes("error: invalid_auth"));
  input(sheet.querySelector("[aria-label='Agent id to confirm']"), "kira");
  await new Promise((r) => setTimeout(r, 10));
  expect((await button("Archive agent")).disabled).toBe(true); // running: stop first
  (await button("Stop")).click();
  const archive = await until(() => Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Archive agent" && !b.disabled));
  input(sheet.querySelector("#agent-name"), "Kira R");
  (await button("Rename")).click();
  await until(() => calls.some((c) => c[0] === "RenameProfile"));
  archive.click();
  await until(() => calls.some((c) => c[0] === "ArchiveProfile"));
  expect(calls.filter((c) => c[0] !== "Conversations")).toEqual([
    ["ProfileLifecycle", "kira", "stop"],
    ["RenameProfile", "kira", "Kira R"],
    ["ArchiveProfile", "kira"],
  ]);
  await until(() => root.querySelector(".tile")!.textContent?.includes("Stead"));
});

test("profile.changed updates the list; archived removes it", async () => {
  const root = await mount();
  const fire = (payload: object) =>
    handlers.forEach((fn) => fn({ generation: 1, profile_id: "kira", event: { seq: 1, cursor: "h1.x", profile_id: "kira", conversation_id: "", kind: "profile.changed", payload } }));
  fire({ id: "kira", name: "Kira", state: "stopped" });
  let rows = await menuRows(root);
  expect(rows.find((r) => r.includes("Kira"))).toContain("stopped");
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  fire({ id: "kira", name: "Kira", state: "archived" });
  await new Promise((r) => setTimeout(r, 20));
  const { profiles: list } = await import("../src/state/profile");
  expect(list.value.map((p) => p.id)).toEqual(["default", "scout"]);
});

test("a cold attach with every profile stopped lists them and starts one", async () => {
  profiles = profiles.map((p) => ({ id: p.id, name: p.name, state: "stopped" }));
  let running = false;
  const app = (window as any).go.main.App;
  app.Info = () => (running ? reply({ product: "Stead", protocol_version: 2, capabilities: ["context"] }) : Promise.reject(JSON.stringify({ code: "unavailable", message: "no profile is running", retryable: true })));
  const root = await mount(() => root0()?.querySelector(".profile-notice"));
  const notice = root.querySelector(".profile-notice")!;
  expect(notice.textContent).toContain("Stead is stopped.");
  expect((await menuRows(root)).some((r) => r.includes("Kira") && r.includes("stopped"))).toBe(true);
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  expect(calls.some((c) => c[0] === "Conversations")).toBe(false);

  running = true;
  (await button("Start Stead")).click();
  await until(() => calls.some((c) => c[0] === "ProfileLifecycle"));
  expect(calls).toContainEqual(["ProfileLifecycle", "default", "start"]);
  handlers.forEach((fn) => fn({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "h1.x", profile_id: "default", conversation_id: "", kind: "profile.changed", payload: { id: "default", name: "Stead", state: "running" } } }));
  await until(() => calls.some((c) => c[0] === "Conversations"));
  const { info } = await import("../src/shell/data");
  await until(() => info.value);
  expect(root.querySelector(".profile-notice")).toBeNull();
});

const root0 = () => document.body.firstElementChild as HTMLElement | null;
