// Imported history in the shell: a folded, paged, read-only sidebar section per profile,
// kept apart from the live list, and openArchive for the ⌘K palette.
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";

let calls: unknown[][] = [];
let snapshotGate: Promise<void> = Promise.resolve();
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
const archived = (id: string, title: string, at: string) => conversation(id, { title, origin: "archive", writable: false, last_activity_at: at });

const live: Record<string, Conversation[]> = {
  default: [conversation("c1", { title: "live one" })],
  other: [conversation("o1", { title: "other live" })],
};
const archivePages: Record<string, Record<string, { conversations: Conversation[]; next_cursor?: string }>> = {
  default: {
    "": { conversations: [archived("archive-a1", "First import", "2025-03-04T10:00:00Z")], next_cursor: "p2" },
    p2: { conversations: [archived("archive-a2", "Second import", "2025-02-01T10:00:00Z")] },
  },
  other: { "": { conversations: [archived("archive-o1", "Other import", "2025-01-02T10:00:00Z")] } },
};

function installBridge() {
  calls = [];
  const reply = (data: unknown, profile: string) => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  window.runtime = { EventsOn: () => () => {} };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }),
        Profiles: () =>
          reply(
            {
              profiles: [
                { id: "default", name: "Stead" },
                { id: "other", name: "Other" },
              ],
            },
            "",
          ),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversations.archive"] }, ""),
        Conversations: (...args: unknown[]) => {
          calls.push(["Conversations", ...args]);
          const [p, origin, , cursor] = args as [string, string, number, string];
          return reply(origin === "archive" ? archivePages[p][cursor] : { conversations: live[p] }, p);
        },
        Snapshot: async (...args: unknown[]) => {
          calls.push(["Snapshot", ...args]);
          const [p, id] = args as [string, string];
          await snapshotGate;
          return reply({ version: "1", conversation: archived(id, "Deep import", "2024-12-01T10:00:00Z"), queue: { items: [] }, rows: [], has_more: false }, p);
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

async function mount() {
  const { slots } = await import("../src/shell/slots");
  slots.transcript = ({ conversation }) => <div class="stand-in-transcript">rows of {conversation.id}</div>;
  slots.composer = () => <textarea class="stand-in-composer" />;
  slots.panel = () => <aside class="stand-in-panel" />;
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(".archive-group"));
  return root;
}

const archiveCalls = () => calls.filter((c) => c[0] === "Conversations" && c[2] === "archive");
const fold = (root: HTMLElement) => root.querySelector<HTMLButtonElement>(".archive-group .sect.fold")!;
const row = (root: HTMLElement, id: string) => root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${id}"]`);
const key = (code: string, extra: KeyboardEventInit = {}) =>
  window.dispatchEvent(new KeyboardEvent("keydown", { code, metaKey: true, bubbles: true, cancelable: true, ...extra }));

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  snapshotGate = Promise.resolve();
  installBridge();
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

test("Imported history is folded, separate from the live list, dated and paged once", async () => {
  const root = await mount();
  expect(calls).toContainEqual(["Conversations", "default", "", 0, ""]);
  expect(archiveCalls()).toEqual([["Conversations", "default", "archive", 0, ""]]);
  expect(fold(root).getAttribute("aria-expanded")).toBe("false");
  expect(fold(root).textContent).toBe("Imported history");
  expect(row(root, "archive-a1")).toBeNull();
  expect(root.querySelector(".conv-list:not(.archive-list)")!.textContent).not.toContain("import");

  fold(root).click();
  await until(() => row(root, "archive-a1"));
  const entry = row(root, "archive-a1")!.closest(".conv")!;
  expect(row(root, "archive-a1")!.getAttribute("tabindex")).toBe("0");
  expect(entry.textContent).toContain("First import");
  expect(entry.textContent).toContain("Mar 4, 2025");
  expect(entry.querySelector(".conv-more")).toBeNull();

  root.querySelector<HTMLButtonElement>(".archive-more")!.click();
  await until(() => row(root, "archive-a2"));
  expect(archiveCalls()).toEqual([
    ["Conversations", "default", "archive", 0, ""],
    ["Conversations", "default", "archive", 0, "p2"],
  ]);
  expect(root.querySelector(".archive-more")).toBeNull();
});

test("an opened archive is read-only: no panel, no model picker, no stop, not in live stepping", async () => {
  const root = await mount();
  fold(root).click();
  (await until(() => row(root, "archive-a1")))!.click();
  await until(() => root.querySelector(".conversation-pane"));
  expect(root.textContent).toContain("rows of archive-a1");
  const { activeStore } = await import("../src/state/profile");
  const { shownConversation } = await import("../src/shell/data");
  expect(shownConversation(activeStore.value)).toMatchObject({ id: "archive-a1", origin: "archive", writable: false });

  key("KeyI");
  key("Period");
  key("KeyM", { shiftKey: true });
  await new Promise((r) => setTimeout(r, 20));
  const { panelStack } = await import("../src/panel/state");
  const { announcement } = await import("../src/shell/state");
  expect(panelStack.value).toEqual([]);
  expect(root.querySelector(".stand-in-panel")).toBeNull();
  expect(announcement.value).toBe("This conversation is read-only; its model cannot be changed here.");

  key("ArrowDown", { altKey: true });
  await until(() => activeStore.value.selected.value === "c1");
  key("Tab", { ctrlKey: true, metaKey: false });
  await new Promise((r) => setTimeout(r, 10));
  expect(activeStore.value.selected.value).toBe("c1");
});

test("openArchive reveals an archive beyond the loaded page and unfolds the section", async () => {
  const root = await mount();
  const { openArchive } = await import("../src/shell/data");
  const { archivesOpen } = await import("../src/shell/state");
  expect(await openArchive("c1")).toBe(false);
  expect(await openArchive("archive-deep")).toBe(true);
  expect(calls).toContainEqual(["Snapshot", "default", "archive-deep", 1]);
  expect(archivesOpen.value).toBe(true);
  await until(() => root.textContent?.includes("rows of archive-deep"));
  expect(await openArchive("archive-a1")).toBe(true);
  await until(() => root.textContent?.includes("rows of archive-a1"));
  expect(row(root, "archive-a1")!.getAttribute("aria-selected")).toBe("true");
});

test("openArchive loses to a later open, another selection or a profile switch", async () => {
  await mount();
  const { openArchive, selectConversation, switchProfile } = await import("../src/shell/data");
  const { activeStore, profileStore } = await import("../src/state/profile");
  let release!: () => void;
  snapshotGate = new Promise((r) => (release = r));

  const slow = openArchive("archive-deep");
  expect(await openArchive("archive-a1")).toBe(true);
  release();
  expect(await slow).toBe(false);
  expect(activeStore.value.selected.value).toBe("archive-a1");

  snapshotGate = new Promise((r) => (release = r));
  const overtaken = openArchive("archive-deep");
  selectConversation("c1");
  release();
  expect(await overtaken).toBe(false);
  expect(activeStore.value.selected.value).toBe("c1");

  snapshotGate = new Promise((r) => (release = r));
  const moved = openArchive("archive-deep");
  switchProfile("other");
  release();
  expect(await moved).toBe(false);
  expect(profileStore("default").selected.value).toBe("c1");
  expect(profileStore("other").selected.value).toBeNull();
});

test("each profile pages its own imported history", async () => {
  const root = await mount();
  const { switchProfile } = await import("../src/shell/data");
  fold(root).click();
  await until(() => row(root, "archive-a1"));
  switchProfile("other");
  await until(() => row(root, "archive-o1"));
  expect(row(root, "archive-a1")).toBeNull();
  switchProfile("default");
  await until(() => row(root, "archive-a1"));
  expect(archiveCalls().map((c) => c[1])).toEqual(["default", "other"]);
});

test("on a phone an archive opens over the list and Back returns to it", async () => {
  window.innerWidth = 390;
  const root = await mount();
  fold(root).click();
  (await until(() => row(root, "archive-a1")))!.click();
  await until(() => root.querySelector(".shell")!.getAttribute("data-phone") === "detail");
  root.querySelector<HTMLButtonElement>(".phone-back")!.click();
  await until(() => root.querySelector(".shell")!.getAttribute("data-phone") === "list");
  expect(row(root, "archive-a1")).not.toBeNull();
});

test("a daemon without conversations.archive is never asked for imported history", async () => {
  const bound = window.go.main.App;
  bound.Info = () => Promise.resolve({ generation: 1, profile_id: "", data: { product: "Stead", protocol_version: 2, capabilities: [] } });
  const { start } = await import("../src/shell/app");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = start(root);
  await until(() => root.querySelector(".conv-row"));
  await new Promise((r) => setTimeout(r, 20));
  expect(archiveCalls()).toEqual([]);
  expect(root.querySelector(".archive-group")).toBeNull();
});
