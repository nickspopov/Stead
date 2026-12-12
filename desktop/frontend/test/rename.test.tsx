// Rename (conversation.rename): the page title and the row menu open the Rename
// sheet for local roots in the session catalog only; validation, errors, the
// receipt, the profile guard and phone Back.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";

let list: Conversation[];
let profiles: { id: string; name: string; state?: string }[];
let renames: unknown[][];
let answer: (args: unknown[]) => Promise<unknown>;
let dispose: (() => void) | null = null;
let handlers: ((e: unknown) => void)[] = [];

const conversation = (id: string, over: Partial<Conversation> = {}): Conversation => ({
  id,
  name: id,
  title: id,
  origin: "local",
  writable: true,
  model: { provider: "fake", model: "echo" },
  active: false,
  last_activity_at: new Date().toISOString(),
  ...over,
});

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  renames = [];
  profiles = [{ id: "default", name: "Stead" }];
  list = [
    conversation("c1", { name: "release", title: "release" }),
    conversation("legacy", { name: undefined, title: "old root" }),
    conversation("dm", { name: undefined, title: "DM", origin: "slack" }),
  ];
  answer = (args) => {
    const c = list.find((x) => x.id === args[2])!;
    c.name = c.title = args[3] as string;
    return reply({ request_id: args[1], command_id: "cmd", type: "conversation.rename", conversation_id: args[2], status: "settled" });
  };
  handlers = [];
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => {}) };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }),
        Profiles: () => reply({ profiles }, ""),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.rename"] }, ""),
        Conversations: () => reply({ conversations: list }),
        RenameConversation: (...args: unknown[]) => (renames.push(args), answer(args)),
      },
    },
  };
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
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

async function mount() {
  const { slots } = await import("../src/shell/slots");
  slots.transcript = () => <div />;
  slots.composer = () => <textarea />;
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

const row = (root: HTMLElement, id: string) => root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${id}"]`)!;
const menuLabels = async (root: HTMLElement, id: string) => {
  row(root, id).dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
  const menu = await until(() => document.querySelector<HTMLElement>("[role=menu]"));
  const labels = Array.from(menu.querySelectorAll<HTMLButtonElement>(".mi")).map((b) => b.textContent + (b.disabled ? " (disabled)" : ""));
  menu.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  await until(() => !document.querySelector("[role=menu]"));
  return labels;
};
const sheet = () => document.querySelector<HTMLElement>(".sheet.rename");
const input = () => sheet()!.querySelector<HTMLInputElement>("input")!;
const type = async (value: string) => {
  input().value = value;
  input().dispatchEvent(new Event("input", { bubbles: true }));
  await new Promise((r) => setTimeout(r));
};
const submit = () => sheet()!.querySelector<HTMLButtonElement>("button[type=submit]")!;

test("only local roots in the session catalog offer Rename", async () => {
  const root = await mount();
  expect(await menuLabels(root, "c1")).toContain("Rename…");
  expect(await menuLabels(root, "legacy")).not.toContain("Rename…");
  root.querySelector<HTMLButtonElement>(".sect.fold")!.click();
  await until(() => row(root, "dm"));
  expect(await menuLabels(root, "dm")).not.toContain("Rename…");

  row(root, "legacy").click();
  const h1 = await until(() => root.querySelector(".page-h h1"));
  expect(h1.textContent).toBe("old root");
  expect(h1.querySelector("button")).toBeNull();
});

test("the title opens the sheet; a valid new name is sent trimmed and the list refreshes", async () => {
  const root = await mount();
  row(root, "c1").click();
  const title = await until(() => root.querySelector<HTMLButtonElement>(".page-h h1 button.title-rename"));
  expect(title.textContent).toBe("release");
  expect(title.getAttribute("aria-haspopup")).toBe("dialog");
  title.click();
  await until(sheet);
  await until(() => document.activeElement === input());
  expect(input().value).toBe("release");
  expect(submit().disabled).toBe(true);

  await type("   ");
  expect(submit().disabled).toBe(true);
  await type("  Release 2.5  ");
  submit().click();
  await until(() => !sheet());
  expect(renames).toHaveLength(1);
  const [p, rid, id, name] = renames[0];
  expect([p, id, name]).toEqual(["default", "c1", "Release 2.5"]);
  expect(String(rid)).toMatch(/^desktop-[0-9a-f]{32}$/);
  await until(() => row(root, "c1").textContent === "Release 2.5");
  await until(() => root.querySelector(".page-h h1")!.textContent === "Release 2.5");
});

test("a taken name, a rejected receipt and a transport error stay in the sheet", async () => {
  const root = await mount();
  row(root, "c1").click();
  (await until(() => root.querySelector<HTMLButtonElement>(".title-rename"))).click();
  await until(sheet);

  answer = () => Promise.reject(JSON.stringify({ code: "conflict", message: "conflict: sessions: name already exists", retryable: false }));
  await type("inbox");
  submit().click();
  await until(() => sheet()!.querySelector("[role=alert]")?.textContent === "Another conversation already has this name.");
  expect(input().getAttribute("aria-invalid")).toBe("true");

  answer = (args) => reply({ request_id: args[1], command_id: "cmd", type: "conversation.rename", conversation_id: "c1", status: "rejected", detail: "not renamable" });
  submit().click();
  await until(() => sheet()!.querySelector("[role=alert]")?.textContent === "not renamable");

  answer = () => Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon unreachable", retryable: true }));
  submit().click();
  await until(() => sheet()!.querySelector("[role=alert]")?.textContent === "daemon unreachable");
  expect(renames).toHaveLength(3);
  expect(new Set(renames.map((a) => a[1])).size).toBe(3);
  expect(row(root, "c1").textContent).toBe("release");
});

test("a profile that stops cannot rename", async () => {
  const root = await mount();
  const stopped = { id: "default", name: "Stead", state: "stopped" };
  handlers.forEach((fn) => fn({ generation: 1, profile_id: "default", event: { seq: 2, cursor: "x:2", profile_id: "default", kind: "profile.changed", payload: stopped } }));
  expect(await menuLabels(root, "c1")).toContain("Rename… (disabled)");
  row(root, "c1").click();
  const h1 = await until(() => root.querySelector(".page-h h1"));
  expect(h1.querySelector("button")).toBeNull();
});

test("on a phone the touch menu reaches Rename and Back closes the sheet", async () => {
  window.innerWidth = 390;
  const root = await mount();
  root.querySelector<HTMLButtonElement>(`.conv-row[data-id="c1"] ~ .conv-trail .conv-more`)!.click();
  const menu = await until(() => document.querySelector<HTMLElement>("[role=menu]"));
  Array.from(menu.querySelectorAll<HTMLButtonElement>(".mi")).find((b) => b.textContent === "Rename…")!.click();
  await until(sheet);
  const { phoneBack } = await import("../src/shell/phone");
  phoneBack();
  await until(() => !sheet());
  expect(renames).toHaveLength(0);
});

test("removing the target dismisses the rename overlay", async () => {
  const root = await mount();
  row(root, "c1").click();
  (await until(() => root.querySelector<HTMLButtonElement>('.main-bar [aria-label="Conversation"]'))).click();
  const menu = await until(() => document.querySelector<HTMLElement>("[role=menu]"));
  Array.from(menu.querySelectorAll<HTMLButtonElement>(".mi")).find((b) => b.textContent === "Rename…")!.click();
  await until(sheet);
  const { activeStore } = await import("../src/state/profile");
  const { renameTarget } = await import("../src/shell/state");
  activeStore.value.conversations.value = [];
  await until(() => !sheet() && !renameTarget.value);
});
