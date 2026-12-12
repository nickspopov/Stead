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
import { memoryState, openMemoryFile, seenKey } from "../src/memory/state";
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

const day0 = Date.UTC(2026, 10, 13) / 1000; // Nov 13, 2026
const days = Array.from({ length: 30 }, (_, i) => ({ date: new Date((day0 + i * 86400) * 1000).toISOString().slice(0, 10), reads: i === 29 ? 1200 : i % 2 }));
const now = Math.floor(Date.now() / 1000);

// Read statistics per revision: deep/n60.md stands for a file past the 50 a listing shows.
function stats(revision: string) {
  const stat = (path: string, reads: number, last_read?: number, always_loaded = false) => ({ path, reads, reads_7d: Math.min(reads, 3), reads_30d: Math.min(reads, 8), last_read, last_edited: 1795600000, always_loaded });
  const entries =
    revision === rev1
      ? [stat("MEMORY.md", 0, undefined, true), stat("deep/n60.md", 40, now - 7200), stat("people/sam.md", 2, now - 60), stat("preferences.md", 0)]
      : [stat("MEMORY.md", 0, undefined, true), stat("preferences.md", 5, now - 30)];
  return { revision, tracking_since: day0, days, entries, total: entries.length };
}

beforeEach(() => {
  generationNo += 1; // a fresh generation gives every test fresh profile stores
  handlers.length = 0;
  head = rev1;
  localStorage.removeItem(seenKey);
  app = {
    MemoryTree: vi.fn<Handler>((_p, revision, dir) => reply(tree((revision as string) || head, dir as string))),
    MemoryFile: vi.fn<Handler>((_p, revision, path) => reply({ ...fixture("memory_file"), revision: revision || head, path })),
    MemoryStats: vi.fn<Handler>((_p, revision) => reply(stats((revision as string) || head))),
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
  await click(root.querySelector('.mem-head [role="radio"]:not([aria-checked="true"])'));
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

const rows = () => Array.from(root.querySelectorAll(".mem-table tbody .mem-open")).map((b) => b.getAttribute("data-path"));
const tab = (label: string) => click(Array.from(root.querySelectorAll('.mem-bar [role="radio"]')).find((b) => b.textContent === label));

test("insights: chart, counters, sort, unread filter and opening a file beyond the listing", async () => {
  await mount(<MemorySection store={store()} />);
  expect(app.MemoryStats).toHaveBeenCalledTimes(1); // page entry
  expect(app.MemoryStats).toHaveBeenLastCalledWith("default", rev1);
  await tab("Insights");
  expect(app.MemoryStats).toHaveBeenCalledTimes(2); // tab entry

  const bars = root.querySelectorAll(".mem-bars > li");
  expect(bars.length).toBe(30);
  expect(bars[0].querySelector(".sr-only")!.textContent).toBe("Nov 13: 0 reads");
  expect(bars[29].querySelector(".sr-only")!.textContent).toBe("Dec 12: 1200 reads");
  expect(root.querySelector(".mem-counters")!.textContent).toContain("1.2K");
  expect(text()).toContain("Tracking since Nov 13, 2026");

  expect(rows()).toEqual(["deep/n60.md", "people/sam.md", "MEMORY.md", "preferences.md"]);
  const memoryRow = root.querySelector('.mem-open[data-path="MEMORY.md"]')!.closest("tr")!;
  expect(memoryRow.textContent).toContain("Always loaded");
  expect(memoryRow.querySelector(".mem-col-last")!.textContent).toBe("—");
  await click(Array.from(root.querySelectorAll('.mem-ins-tools [role="radio"]')).find((b) => b.textContent === "Recent"));
  expect(rows()).toEqual(["people/sam.md", "deep/n60.md", "MEMORY.md", "preferences.md"]);
  await click(root.querySelector(".mem-check input"));
  expect(rows()).toEqual(["preferences.md"]); // the always-loaded root is never unread

  await click(button("Refresh reads"));
  expect(app.MemoryStats).toHaveBeenCalledTimes(3);

  await click(root.querySelector(".mem-check input"));
  await click(root.querySelector('.mem-open[data-path="deep/n60.md"]'));
  expect(app.MemoryFile).toHaveBeenLastCalledWith("default", rev1, "deep/n60.md");
  expect(root.querySelector(".mem-tree")).toBeTruthy();
  const facts = root.querySelector(".mem-facts")!.textContent!;
  expect(facts).toContain("Total40");
  expect(facts).toContain("7 days3");
  expect(facts).toContain("30 days8");
  expect(facts).toContain("Last read");
  expect(root.querySelector(".mem-meta")!.textContent).toContain("changed"); // last edited from stats: not in a listing
});

test("reader: loading, unavailable, unknown, no reads since tracking started and always loaded", async () => {
  const uninstall = installMemory();
  let answer: (v: unknown) => void = () => {};
  app.MemoryStats.mockImplementation(() => new Promise((ok) => (answer = ok)));
  await mount(<MemorySection store={store()} />);
  await click(path("preferences.md"));
  expect(root.querySelector(".mem-reads-note")!.textContent).toBe("Loading reads…");
  await act(async () => answer(await reply(stats(rev1))));
  await flush();
  expect(root.querySelector(".mem-reads-note")!.textContent).toBe("No reads since tracking started Nov 13, 2026.");
  await click(path("MEMORY.md"));
  expect(root.querySelector(".mem-reads")!.textContent).toContain("Always loaded");
  await click(path("people/"));
  await click(path("people/sam.md"));
  expect(root.querySelector(".mem-facts")).toBeTruthy();

  app.MemoryStats.mockImplementation(() => Promise.reject(JSON.stringify({ code: "internal", message: "stats failed", retryable: false })));
  await commit(rev2);
  expect(root.querySelector(".mem-reads-note")!.textContent).toBe("Reads unavailable."); // rev1 stats were dropped with the revision
  await tab("Insights");
  expect(root.querySelector(".mem-error")!.textContent).toBe("Could not load insights: stats failed");
  expect(root.querySelector(".mem-table")).toBeNull();

  app.MemoryStats.mockImplementation((_p, revision) => reply(stats(revision as string)));
  await click(button("Refresh reads"));
  await click(root.querySelector('.mem-open[data-path="MEMORY.md"]'));
  await click(path("people/sam.md")); // in the rev2 tree, absent from its statistics
  expect(root.querySelector(".mem-reads-note")!.textContent).toBe("Reads unknown for this file.");
  uninstall();
});

test("insights: an answer for a superseded revision never lands", async () => {
  const uninstall = installMemory();
  const pending: Record<string, (v: unknown) => void> = {};
  app.MemoryStats.mockImplementation((_p, revision) => new Promise((ok) => (pending[revision as string] = ok)));
  await mount(<MemorySection store={store()} />);
  await tab("Insights");
  await commit(rev2);
  expect(app.MemoryStats).toHaveBeenLastCalledWith("default", rev2);
  await act(async () => pending[rev2](await reply(stats(rev2))));
  await act(async () => pending[rev1](await reply(stats(rev1))));
  await flush();
  expect(rows()).toEqual(["preferences.md", "MEMORY.md"]);
  uninstall();
});

test("a commit supersedes an in-flight initial tree and stale replies cannot reset Insights", async () => {
  const uninstall = installMemory();
  const pending: ((v: unknown) => void)[] = [];
  app.MemoryTree.mockImplementation(() => new Promise((ok) => pending.push(ok)));
  await mount(<MemorySection store={store()} />);
  await commit(rev2);
  expect(pending).toHaveLength(2);
  await act(async () => pending[1](await reply(tree(rev2, ""))));
  await flush();
  await act(async () => pending[0](await reply(tree(rev1, ""))));
  await flush();
  expect(memoryState(store()).revision.value).toBe(rev2);
  expect(memoryState(store()).stats.value?.revision).toBe(rev2);
  expect(app.MemoryStats).toHaveBeenCalledTimes(1);
  uninstall();
});

test("cold /memory and mount share the first load and wait for a superseding commit", async () => {
  const uninstall = installMemory();
  const pending: ((v: unknown) => void)[] = [];
  app.MemoryTree.mockImplementation(() => new Promise((ok) => pending.push(ok)));
  const command = openMemoryFile(store(), "preferences.md");
  await mount(<MemorySection store={store()} />);
  expect(pending).toHaveLength(1);
  await commit(rev2);
  await act(async () => pending[0](await reply(tree(rev1, ""))));
  await flush();
  expect(app.MemoryFile).not.toHaveBeenCalled();
  await act(async () => pending[1](await reply(tree(rev2, ""))));
  await command;
  expect(app.MemoryFile).toHaveBeenCalledWith("default", rev2, "preferences.md");
  expect(memoryState(store()).file.value?.revision).toBe(rev2);
  uninstall();
});
