// History of a memory file: read-only versions pinned to the revision the
// file was read at, a comparison with the previous version, pages for long
// histories, an honest empty state, errors with retry, and no write actions.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { MemoryVersion } from "../src/bridge/types";
import { MemorySection } from "../src/memory/memory";
import { memoryState } from "../src/memory/state";
import { historyState } from "../src/memory/versions";
import { connection, home, profileStore } from "../src/state/profile";

const rev = "3f9c2d7e8a1b4c5d6e7f8091a2b3c4d5e6f70812";
const sha = (n: number) => n.toString(16).padStart(40, "0");
const base = Date.UTC(2026, 11, 1, 9, 30) / 1000;

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let generationNo = 100;

const reply = (data: unknown) => Promise.resolve({ generation: generationNo, profile_id: "default", data: structuredClone(data) });
const fail = (code: string, message: string) => Promise.reject(JSON.stringify({ code, message, retryable: false }));

/** texts[i] is version i (newest first); undefined is a deletion. */
let texts: (string | undefined)[] = [];
let total = 0;

function version(i: number): MemoryVersion {
  const t = texts[i];
  const older = texts[i + 1];
  return {
    commit: sha(i + 1),
    parent: sha(i + 2),
    time: base - i * 3600,
    author: i === 1 ? "Sam" : "Stead",
    message: i === 0 ? "Trim open items\n\nOnly the active ones stay." : `Edit ${i}`,
    change: t === undefined ? "deleted" : i + 1 >= total || older === undefined ? "added" : "modified",
  };
}

beforeEach(() => {
  generationNo += 1;
  const body = Array.from({ length: 20 }, (_, i) => `line ${i}`).join("\n");
  texts = [`# Notes\n${body}\n- one\n`, `# Notes\n${body}\n- one\n- two <script>alert(1)</script>\n`, undefined, "# Notes\nold\n"];
  total = texts.length;
  app = {
    MemoryTree: vi.fn<Handler>((_p, revision, dir) =>
      reply({ revision: (revision as string) || rev, dir, entries: [{ path: "notes.md", directory: false, last_edited: base }, { path: "other.md", directory: false, last_edited: base }], total: 2 }),
    ),
    MemoryFile: vi.fn<Handler>((_p, revision, path) => reply({ revision, path, content: { text: texts[0], bytes: texts[0]!.length } })),
    MemoryStats: vi.fn<Handler>((_p, revision) => reply({ revision, tracking_since: base, days: [], entries: [], total: 0 })),
    MemoryHistory: vi.fn<Handler>((_p, revision, path, cursor, limit) => {
      const from = Number(cursor || 0);
      const to = Math.min(total, from + (limit as number));
      const versions = Array.from({ length: to - from }, (_, k) => version(from + k));
      return reply({ revision, path, versions, ...(to < total ? { next_cursor: String(to) } : {}) });
    }),
    MemoryVersion: vi.fn<Handler>((_p, revision, commit, path) => {
      const i = Number.parseInt(commit as string, 16) - 1;
      const side = (j: number) => ({ commit: sha(j + 1), ...(texts[j] !== undefined && j < total ? { content: { text: texts[j], bytes: texts[j]!.length } } : {}) });
      return reply({ revision, path, current: side(i), previous: side(i + 1) });
    }),
  };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  window.runtime = { EventsOn: () => () => {} };
  adopt(generationNo);
  home.value = { home: "/tmp/home", generation: generationNo, connection: "connected" };
  connection.value = "connected";
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function flush() {
  for (let round = 0; round < 6; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

const store = () => profileStore("default");
const text = () => root.textContent ?? "";
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
const rows = () => Array.from(root.querySelectorAll<HTMLElement>(".mem-ver"));

async function click(el: Element | undefined | null) {
  expect(el).toBeTruthy();
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

async function openHistory(path = "notes.md") {
  await act(() => {
    render(<MemorySection store={store()} />, root);
  });
  await flush();
  await click(root.querySelector(`[data-path="${path}"]`));
  await click(button("Show history"));
}

test("history: versions at the file's revision, newest compared with its previous version, no write actions", async () => {
  await openHistory();
  expect(app.MemoryHistory).toHaveBeenCalledWith("default", rev, "notes.md", "", 50);
  expect(app.MemoryVersion).toHaveBeenCalledWith("default", rev, sha(1), "notes.md");
  expect(button("Hide history")!.getAttribute("aria-pressed")).toBe("true");
  // File-only controls give way; nothing restores, reverts or edits.
  expect(button("Copy source")).toBeUndefined();
  expect(root.querySelector(".mem-head .seg")).toBeNull();
  for (const b of root.querySelectorAll("button:not(.mem-ver)")) {
    expect(`${b.textContent} ${b.getAttribute("aria-label") ?? ""}`).not.toMatch(/restore|revert|edit|save|delete|undo/i);
  }
  expect(rows().map((r) => r.querySelector(".mem-ver-msg")!.textContent)).toEqual(["Trim open items", "Edit 1", "Edit 2", "Edit 3"]);
  expect(rows()[0].getAttribute("aria-current")).toBe("true");
  expect(rows()[0].textContent).toContain("Current");
  expect(rows()[1].textContent).toContain("Sam");
  expect(rows()[2].textContent).toContain("Deleted");
  expect(rows()[3].textContent).toContain("Added");
  // Author, full message body and commit of the selected version.
  const head = root.querySelector(".mem-ver-head")!;
  expect(head.textContent).toContain("Only the active ones stay.");
  expect(head.textContent).toContain(sha(1).slice(0, 7));
  // The comparison: one removed line; the unchanged run before it is folded.
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("−1 line vs previous version");
  const removed = root.querySelectorAll(".mem-dl.del");
  expect(removed).toHaveLength(1);
  // Untrusted text stays text.
  expect(removed[0].querySelector(".mem-dl-text")!.textContent).toBe("Removed: - two <script>alert(1)</script>");
  expect(root.querySelector(".mem-diff script")).toBeNull();
  const gap = root.querySelector(".mem-gap")!;
  expect(gap.textContent).toContain("Show 19 lines unchanged");
  const shown = root.querySelectorAll(".mem-dl").length;
  await click(gap);
  expect(root.querySelectorAll(".mem-dl").length).toBe(shown + 19);
  // Full file shows every line of both versions.
  await click(Array.from(root.querySelectorAll(".mem-cmp-bar [role=radio]")).find((r) => r.textContent === "Full file"));
  expect(root.querySelectorAll(".mem-dl")).toHaveLength(23);
  // Hide returns to the file.
  await click(button("Hide history"));
  expect(root.querySelector(".mem-hist")).toBeNull();
  expect(button("Copy source")).toBeTruthy();
});

test("history: deleted and first versions, keyboard selection", async () => {
  await openHistory();
  rows()[0].focus();
  await act(() => {
    rows()[0].closest("ol")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
  });
  await flush();
  expect(app.MemoryVersion).toHaveBeenLastCalledWith("default", rev, sha(2), "notes.md");
  expect(document.activeElement).toBe(rows()[1]);
  await click(rows()[2]);
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("Deleted · 2 lines removed");
  expect(root.querySelector(".mem-cmp-bar .seg")).toBeNull();
  await act(() => {
    rows()[2].closest("ol")!.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
  });
  await flush();
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("First version · 2 lines");
  expect(root.querySelectorAll(".mem-dl.add")).toHaveLength(2);
});

test("history: a long history loads older pages on request", async () => {
  total = 130;
  texts = Array.from({ length: 130 }, (_, i) => `# Notes\nrevision ${130 - i}\n`);
  await openHistory();
  expect(rows()).toHaveLength(50);
  expect(root.querySelector(".mem-hist-cap")!.textContent).toBe("Versions50+");
  // A failed older page keeps the loaded versions, names no cause it cannot know, and retries that page.
  app.MemoryHistory.mockImplementationOnce(() => fail("not_found", "memory file not found"));
  await click(button("Show older versions"));
  expect(rows()).toHaveLength(50);
  expect(root.querySelector(".mem-hist-error")!.textContent).toBe("Could not load older versions: History is unavailable for this file at this revision.Try again");
  await click(button("Try again"));
  expect(rows()).toHaveLength(100);
  expect(app.MemoryHistory).toHaveBeenLastCalledWith("default", rev, "notes.md", "50", 50);
  await click(button("Show older versions"));
  expect(rows()).toHaveLength(130);
  expect(button("Show older versions")).toBeUndefined();
  expect(root.querySelector(".mem-hist-cap")!.textContent).toBe("Versions130");
  // Every request stayed pinned to the revision the file was read at.
  for (const call of app.MemoryHistory.mock.calls) expect(call[1]).toBe(rev);
});

test("history: honest empty state and single version", async () => {
  app.MemoryHistory.mockImplementation((_p, revision, path) => reply({ revision, path, versions: [] }));
  await openHistory();
  expect(text()).toContain("No recorded versions of this file.");
  expect(app.MemoryVersion).not.toHaveBeenCalled();
  expect(root.querySelector(".mem-diff")).toBeNull();

  total = 1;
  texts = ["# Only\n"];
  app.MemoryHistory.mockImplementation((_p, revision, path) => reply({ revision, path, versions: [version(0)] }));
  await click(root.querySelector('[data-path="other.md"]'));
  expect(text()).toContain("This is the only version.");
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("First version · 1 line");
});

test("history: errors explain and retry; a late answer for another file is dropped", async () => {
  app.MemoryHistory.mockImplementationOnce(() => fail("not_found", "memory revision not found"));
  await openHistory();
  expect(root.querySelector(".mem-hist-error")!.textContent).toBe("History is unavailable for this file at this revision.Try again");
  await click(button("Try again"));
  expect(rows()).toHaveLength(4);

  app.MemoryVersion.mockImplementationOnce(() => fail("unavailable", "daemon unavailable"));
  await click(rows()[1]);
  expect(root.querySelector(".mem-hist-error")!.textContent).toContain("Could not load this version: daemon unavailable");
  await click(button("Try again"));
  expect(root.querySelector(".mem-hist-error")).toBeNull();
  // Re-added after a deletion: "Added", not "First version".
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("Added · 23 lines");

  // History follows the open file; the slower answer for notes.md never lands.
  let release!: () => void;
  app.MemoryHistory.mockImplementationOnce(
    (_p, revision, path) => new Promise((ok) => (release = () => ok({ generation: generationNo, profile_id: "default", data: { revision, path, versions: [{ ...version(3), commit: sha(99) }] } }))),
  );
  historyState(store()).revision.value = ""; // force a reread of notes.md
  await click(root.querySelector('[data-path="other.md"]'));
  await click(root.querySelector('[data-path="notes.md"]'));
  await click(root.querySelector('[data-path="other.md"]'));
  release();
  await flush();
  expect(memoryState(store()).selected.value).toBe("other.md");
  expect(historyState(store()).path.value).toBe("other.md");
  expect(rows()).toHaveLength(4);
  expect(root.querySelector(`[data-commit="${sha(99)}"]`)).toBeNull();
});

test("history: a version that only adds the final newline is a change, not \"No text changes\"", async () => {
  total = 2;
  texts = ["# Notes\nlast\n", "# Notes\nlast"];
  await openHistory();
  expect(root.querySelector(".mem-cmp-sum")!.textContent).toBe("+1 −1 lines vs previous version");
  const removed = root.querySelector(".mem-dl.del")!;
  expect(removed.querySelector(".mem-dl-eol")!.textContent).toBe("No newline at end of file");
  expect(root.querySelector(".mem-dl.add .mem-dl-eol")).toBeNull();
});
