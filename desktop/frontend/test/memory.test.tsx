// Memory page, fed by the local API fixtures
// (internal/localapi/fixtures). Done checks: file reads use the tree's
// revision; memory.committed rereads the tree and marks files changed since
// the owner opened them; opening clears the mark; a newer revision never
// replaces the open file ("Newer revision · View" rereads it on request).
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Envelope, Info } from "../src/bridge/types";
import { dispatch } from "../src/commands/dispatcher";
import { installMemory } from "../src/memory/index";
import { MemorySection } from "../src/memory/memory";
import { seenKey } from "../src/memory/state";
import { info } from "../src/shell/data";
import { section } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const rev1 = "3f9c2d7e8a1b4c5d6e7f8091a2b3c4d5e6f70812";
const rev2 = "4a0d3e8f9b2c5d6e7f8091a2b3c4d5e6f7081923";
const later = Math.floor(Date.now() / 1000) + 600;

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
const handlers: ((e: Envelope) => void)[] = [];
let root: HTMLElement;
let generationNo = 0;

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: generationNo, profile_id: profile, data: structuredClone(data) });

// rev2 edits preferences.md after the test started; people/sam.md is unchanged.
function tree(revision: string, dir: string) {
  if (dir === "people") {
    return { revision, dir, entries: [{ path: "people/sam.md", directory: false, description: "Sam", last_edited: 1795680000 }], total: 1 };
  }
  const t = fixture("memory_tree");
  if (revision === rev2) {
    t.entries[1].last_edited = later;
  }
  return { ...t, revision };
}

let head = rev1;

beforeEach(() => {
  generationNo += 1; // a fresh generation gives every test fresh profile stores
  handlers.length = 0;
  head = rev1;
  localStorage.removeItem(seenKey);
  app = {
    MemoryTree: vi.fn<Handler>((_p, revision, dir) => reply(tree((revision as string) || head, dir as string))),
    MemoryFile: vi.fn<Handler>((_p, revision, path) => reply({ ...fixture("memory_file"), revision: revision || head, path })),
    OpenURL: vi.fn<Handler>(() => Promise.resolve(true)),
  };
  window.runtime = {
    EventsOn: (_name, fn) => {
      handlers.push(fn);
      return () => handlers.includes(fn) && handlers.splice(handlers.indexOf(fn), 1);
    },
  };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(generationNo);
  home.value = { home: "/tmp/home", generation: generationNo, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

async function mount(node: preact.ComponentChild) {
  await act(() => {
    render(node, root);
  });
  await flush();
}

const store = () => profileStore("default");
const text = () => root.textContent ?? "";
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
const path = (p: string) => root.querySelector(`[data-path="${p}"]`);
const marked = (p: string) => !!path(p)?.querySelector(".mem-new");

async function click(el: Element | undefined | null) {
  expect(el).toBeTruthy();
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

async function commit(revision: string) {
  head = revision;
  await act(() => {
    handlers.slice().forEach((h) => h({ generation: generationNo, profile_id: "default", event: { seq: 1, cursor: "x", profile_id: "default", kind: "memory.committed", payload: { revision } } } as Envelope));
  });
  await flush();
}

test("memory.committed marks changed files, opening clears the mark, the open file is never replaced", async () => {
  const uninstall = installMemory();
  await mount(<MemorySection store={store()} />);
  expect(app.MemoryTree).toHaveBeenCalledWith("default", "", "");
  expect(root.querySelector(".mem-rev")!.textContent).toContain("rev 3f9c2d7");
  expect(marked("preferences.md")).toBe(false);

  await click(path("people/"));
  expect(app.MemoryTree).toHaveBeenLastCalledWith("default", rev1, "people");
  await click(path("preferences.md"));
  expect(app.MemoryFile).toHaveBeenLastCalledWith("default", rev1, "preferences.md");
  // Untrusted Markdown renders inert.
  expect(root.querySelector(".memory-md script")).toBeNull();
  expect(root.querySelector(".memory-md h1")?.textContent).toBe("Preferences");

  // A commit rereads the tree (and the open directory) at the new revision; the open file stays.
  await commit(rev2);
  expect(root.querySelector(".mem-rev")!.textContent).toContain("rev 4a0d3e8");
  expect(app.MemoryTree).toHaveBeenLastCalledWith("default", rev2, "people");
  expect(marked("preferences.md")).toBe(true);
  expect(path("preferences.md")!.getAttribute("aria-label")).toBe("preferences.md, changed since you opened it");
  expect(marked("people/sam.md")).toBe(false);
  expect(app.MemoryFile).toHaveBeenCalledTimes(1);
  expect(root.querySelector(".mem-meta")!.textContent).toContain("rev 3f9c2d7");
  expect(root.querySelector(".mem-newer")!.textContent).toContain("Newer revision");

  // View rereads the open file at the tree's revision and clears the mark.
  await click(button("View"));
  expect(app.MemoryFile).toHaveBeenLastCalledWith("default", rev2, "preferences.md");
  expect(root.querySelector(".mem-newer")).toBeNull();
  expect(marked("preferences.md")).toBe(false);
  // The mark survives a reload of the page: it is kept in localStorage.
  expect(JSON.parse(localStorage.getItem(seenKey)!)["/tmp/home/default"].files["preferences.md"]).toBe(later);
  uninstall();
});

test("a changed file that is not open: the mark clears when it is opened", async () => {
  home.value = { home: "/tmp/home-2", generation: generationNo, connection: "connected" }; // fresh "last opened" record
  const uninstall = installMemory();
  await mount(<MemorySection store={store()} />);
  await commit(rev2);
  expect(marked("preferences.md")).toBe(true);
  expect(root.querySelector(".mem-newer")).toBeNull();
  await click(path("preferences.md"));
  expect(app.MemoryFile).toHaveBeenLastCalledWith("default", rev2, "preferences.md");
  expect(marked("preferences.md")).toBe(false);
  uninstall();
});

test("memory: Source view, path filter, empty tree and /memory", async () => {
  const uninstall = installMemory();
  await mount(<MemorySection store={store()} />);
  await click(path("preferences.md"));
  await click(root.querySelector('[role="radio"]:not([aria-checked="true"])'));
  expect(root.querySelector(".memory-source")!.textContent).toContain("<script>alert(1)</script>");

  const filter = root.querySelector<HTMLInputElement>(".mem-filter")!;
  await act(() => {
    filter.value = "pref";
    filter.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(path("preferences.md")).toBeTruthy();
  expect(path("MEMORY.md")).toBeNull();
  expect(path("people/")).toBeNull();

  section.value = "conversations";
  expect(dispatch("memory", "people/sam.md", { profileId: "default" }, info.value!.capabilities)).toBe(true);
  await flush();
  expect(section.value).toBe("memory");
  expect(app.MemoryFile).toHaveBeenLastCalledWith("default", rev1, "people/sam.md");
  uninstall();

  generationNo += 1;
  adopt(generationNo);
  app.MemoryTree.mockImplementation((_p, revision, dir) => reply({ revision: revision || rev1, dir, entries: [], total: 0 }));
  render(null, root);
  await mount(<MemorySection store={store()} />);
  expect(text()).toContain("No committed memory");
});
