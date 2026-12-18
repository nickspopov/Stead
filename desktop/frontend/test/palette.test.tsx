// The ⌘K palette (spec §3.6, §10 W10). It opens in under 50 ms over 500
// fixture conversations. Also: group order and ranking, the empty-query list
// (needs you, recent, running), an entry for every hidden surface, commands
// with disabled reasons, API-9c message and memory search, ⌘F find in the
// loaded transcript, and Esc restoring focus.
import { afterEach, beforeEach, expect, test, vi, type Mock } from "vitest";
import type { CatalogModel, Conversation, Envelope } from "../src/bridge/types";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8")); // npm test runs in desktop/frontend

const handlers: ((e: Envelope) => void)[] = [];
const models: CatalogModel[] = [
  { provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5", context_window: 200_000, input: ["text"], reasoning: true, thinking_levels: ["low", "medium"] },
  { provider: "openai-codex", id: "gpt-6-astra", name: "Astra 6", context_window: 400_000, input: ["text"], reasoning: true, thinking_levels: ["medium"] },
];
const snapshot = fixture("snapshot");
const mainID: string = snapshot.conversation.id;
const conversation = (id: string, over: Partial<Conversation> = {}): Conversation => ({
  id,
  title: id,
  origin: "local",
  writable: true,
  model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" },
  active: false,
  last_activity_at: new Date().toISOString(),
  ...over,
});

type Bound = (...args: unknown[]) => Promise<unknown>;
let conversations: Conversation[] = [];
let app: Record<string, Mock<Bound>>;
let dispose: (() => void) | null = null;

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  handlers.length = 0;
  Element.prototype.scrollIntoView = vi.fn();
  const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  const page = { conversation_id: mainID, rows: [], has_more: false, runs: [] };
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  app = {
    Profiles: vi.fn<Bound>(() => reply({ profiles: [{ id: "default", name: "Stead" }] }, "")),
    Info: vi.fn<Bound>(() =>
      reply(
        {
          product: "Stead",
          protocol_version: 2,
          capabilities: ["conversation.create", "input.submit", "model.set", "context", "search", "memory", "memory.search"],
          default_model: { provider: "openai-codex", model: "gpt-6-astra" },
        },
        "",
      ),
    ),
    Conversations: vi.fn<Bound>(() => reply({ conversations })),
    Models: vi.fn<Bound>(() => reply({ models }, "")),
    Snapshot: vi.fn<Bound>(() => reply(snapshot)),
    History: vi.fn<Bound>(() => reply(page)),
    HistoryAfter: vi.fn<Bound>(() => reply(page)),
    Context: vi.fn<Bound>(() => reply(fixture("context"))),
    SetModel: vi.fn<Bound>((_p, rid, conv) => reply({ request_id: rid, command_id: "m", type: "model.set", conversation_id: conv, status: "settled" })),
    Submit: vi.fn<Bound>((_p, rid, conv) => reply({ request_id: rid, command_id: "i", type: "input.submit", conversation_id: conv, status: "accepted" })),
    Search: vi.fn<Bound>(() => reply({ query: "", hits: [] })),
    MemorySearch: vi.fn<Bound>(() => reply({ revision: "r1", query: "", matches: [] })),
    MemoryTree: vi.fn<Bound>(() => reply({ revision: "r1", dir: "", entries: [] })),
    MemoryFile: vi.fn<Bound>(() => reply({ revision: "r1", path: "human.md", content: { text: "# Human", bytes: 7 } })),
  };
  window.go = { main: { App: { Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }), ...app } } };
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

/** until waits for fn to hold, checking on every macrotask (no fixed delay). */
async function until<T>(fn: () => T | null | undefined | false, ms = 1000): Promise<T> {
  const end = performance.now() + ms;
  for (;;) {
    const v = fn();
    if (v) {
      return v;
    }
    if (performance.now() > end) {
      throw new Error("timed out");
    }
    await new Promise((r) => setTimeout(r, 0));
  }
}

async function mount() {
  const { boot } = await import("../src/main");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = boot(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

/** press dispatches a keydown on the focused element (or the window), like a real key press. */
function press(code: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const e = new KeyboardEvent("keydown", { code, key: init.key ?? code, bubbles: true, cancelable: true, ...init });
  (document.activeElement && document.activeElement !== document.body ? document.activeElement : window).dispatchEvent(e);
  return e;
}

/** type replaces the value of the focused field and fires input, like typing. */
function type(text: string) {
  const el = document.activeElement as HTMLInputElement | HTMLTextAreaElement;
  el.value = text;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const paletteInput = () => document.querySelector<HTMLInputElement>(".palette-input");
const rows = () => [...document.querySelectorAll<HTMLElement>(".palette-row")];
const activeRow = () => document.querySelector<HTMLElement>(".palette-row.active");

test("⌘K opens in under 50 ms over 500 conversations and filters them fuzzily", async () => {
  conversations = Array.from({ length: 500 }, (_, i) => conversation(`c${i}`, { title: i === 377 ? "release notes" : `conversation ${i}` }));
  await mount();
  // Warm up module code paths once so the measurement is the open itself.
  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  press("Escape", { key: "Escape" });
  await until(() => !paletteInput());

  const started = performance.now();
  press("KeyK", { metaKey: true });
  const input = await until(() => document.activeElement === paletteInput() && paletteInput());
  const opened = performance.now() - started;
  console.log(`palette opened in ${opened.toFixed(1)} ms over ${conversations.length} conversations`);
  expect(opened).toBeLessThan(50);
  expect(rows().filter((r) => r.closest(".palette-list")).length).toBeGreaterThan(0);
  expect(input.getAttribute("placeholder")).toBe("Search conversations, commands, memory…");

  type("rel nts");
  await until(() => activeRow()?.textContent?.includes("release notes"));
  press("Enter", { key: "Enter" });
  await until(() => !paletteInput());
  await until(() => document.querySelector(".conv-row[data-id=\"c377\"][aria-current]") ?? document.querySelector(".conversation-pane"));
  expect(document.querySelector(".detail")!.textContent).toContain("release notes");
});

test("commands come from the dispatcher; disabled ones explain why and are skipped", async () => {
  // A read-only row stands in for an open subagent conversation.
  conversations = [conversation("c1", { title: "stead-dev" }), conversation("c3", { title: "read-only", writable: false })];
  const root = await mount();
  (await until(() => root.querySelector<HTMLButtonElement>('.conv-row[data-id="c3"]'))).click();
  await until(() => root.querySelector(".composer-slot .readonly"));

  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("switch model");
  const model = await until(() => rows().find((r) => r.textContent?.includes("Switch model…")));
  expect(model.getAttribute("aria-disabled")).toBe("true");
  expect(model.textContent).toContain("Read-only conversation");
  expect(model.textContent).toContain("⌘⇧M");
  press("Enter", { key: "Enter" });
  expect(document.querySelector(".picker")).toBeNull();

  type("new conv");
  await until(() => activeRow()?.textContent?.includes("New conversation"));
  press("Enter", { key: "Enter" });
  await until(() => root.querySelector(".create"));
  expect(paletteInput()).toBeNull();
});

test("messages and memory come from API-9c search; a message opens its conversation at the row", async () => {
  conversations = [conversation("c1", { title: "stead-dev" }), conversation(mainID, { title: "inbox" })];
  app.Search.mockImplementation((_p, q) => Promise.resolve({ generation: 1, profile_id: "default", data: { query: q, hits: [{ conversation_id: mainID, message_id: 106, role: "assistant", snippet: { text: "In ~/projects 17 entries.", bytes: 40 } }] } }));
  app.MemorySearch.mockImplementation((_p, q) => Promise.resolve({ generation: 1, profile_id: "default", data: { revision: "r1", query: q, matches: [{ path: "human.md", snippet: { text: "- Name: Sam.", bytes: 20 } }] } }));
  const root = await mount();

  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("e");
  await new Promise((r) => setTimeout(r, 200));
  expect(app.Search).not.toHaveBeenCalled(); // one character never reaches the daemon

  type("entries");
  const message = await until(() => rows().find((r) => r.textContent?.includes("17 entries")));
  expect(app.Search).toHaveBeenCalledWith("default", "entries", 20);
  expect(app.MemorySearch).toHaveBeenCalledWith("default", "entries", "");
  expect(message.textContent).toContain("inbox");
  const captions = [...document.querySelectorAll(".palette-section")].map((s) => s.textContent);
  expect(captions.slice(-2)).toEqual(["Memory files", "Messages"]);

  for (let i = 0; i < rows().length && activeRow() !== message; i++) {
    press("ArrowDown", { key: "ArrowDown" });
    await new Promise((r) => setTimeout(r, 0));
  }
  press("Enter", { key: "Enter" });
  await until(() => root.querySelector('.transcript-scroll .item[data-id="106"]'));
  await until(() => (Element.prototype.scrollIntoView as Mock).mock.instances.some((el) => (el as unknown as HTMLElement).dataset.id === "106"));
});

test("⌘F finds in the loaded transcript of the selected conversation, scope labelled", async () => {
  conversations = [conversation(mainID, { title: "inbox" })];
  const root = await mount();
  root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${mainID}"]`)!.click();
  await until(() => root.querySelector('.transcript-scroll .item[data-id="107"]'));

  press("KeyF", { metaKey: true });
  await until(() => paletteInput());
  expect(document.querySelector(".palette-scope")!.textContent).toBe("Find in loaded transcript · inbox");
  type("archive");
  // Newest first: the running step 108 mentions ~/archive in its code, the owner row 107 in its text.
  await until(() => rows().length === 2 && rows()[0].textContent?.includes("step") && rows()[1].textContent?.includes("Now compare"));
  press("ArrowDown", { key: "ArrowDown" });
  await until(() => activeRow() === rows()[1]);
  expect(app.Search).not.toHaveBeenCalled();
  press("Enter", { key: "Enter" });
  await until(() => (Element.prototype.scrollIntoView as Mock).mock.instances.some((el) => (el as unknown as HTMLElement).dataset.id === "107"));
  // A find hit is a READING intent (spec §5.4): the next resize must not pin the page to the bottom.
  const { reading, readingKey } = await import("../src/transcript/reading");
  expect(reading(readingKey("default", mainID)).mode.value).toBe("reading");
});

test("Esc closes the palette and returns focus to the opener; ⌘K toggles", async () => {
  conversations = [conversation("c1", { title: "stead-dev" })];
  const root = await mount();
  const opener = root.querySelector<HTMLButtonElement>('.conv-row[data-id="c1"]')!;
  opener.focus();
  press("KeyK", { metaKey: true });
  await until(() => document.activeElement === paletteInput());
  press("Escape", { key: "Escape" });
  await until(() => !paletteInput());
  expect(document.activeElement).toBe(opener);

  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  press("KeyK", { metaKey: true });
  await until(() => !paletteInput());
  expect(document.activeElement).toBe(opener);
});

test("ranking: score first, then recency, then input order; an empty query keeps recency order", async () => {
  const { ranked } = await import("../src/palette/palette");
  const items = [
    { title: "release notes", at: 1 },
    { title: "release notes", at: 3 },
    { title: "notes on a release", at: 5 },
    { title: "core", at: 9 },
  ];
  const titles = (q: string) => ranked(items, q, (i) => [i.title], Infinity, (i) => i.at).map((i) => `${i.title}@${i.at}`);
  const table: [string, string[]][] = [
    ["", ["core@9", "notes on a release@5", "release notes@3", "release notes@1"]],
    ["release", ["release notes@3", "release notes@1", "notes on a release@5"]],
    ["rel nts", ["notes on a release@5", "release notes@3", "release notes@1"]], // tokens match in any order
    ["core", ["core@9"]],
    ["zzz", []],
  ];
  for (const [query, want] of table) {
    expect(titles(query), query).toEqual(want);
  }
  expect(ranked(items, "", () => [], 2).map((i) => i.at)).toEqual([1, 3]); // no recency: input order, limited
});

test("groups follow the spec order: Conversations · Actions · Running now · Memory files · Messages · Diagnostics", async () => {
  conversations = [conversation("c1", { title: "kernel notes" })];
  app.Search.mockImplementation((_p, q) => Promise.resolve({ generation: 1, profile_id: "default", data: { query: q, hits: [{ conversation_id: "c1", message_id: 1, role: "assistant", snippet: { text: "kernel restarted", bytes: 16 } }] } }));
  app.MemorySearch.mockImplementation((_p, q) => Promise.resolve({ generation: 1, profile_id: "default", data: { revision: "r1", query: q, matches: [{ path: "kernel.md", snippet: { text: "kernel", bytes: 6 } }] } }));
  await mount();
  const { workData } = await import("../src/work/state");
  const { activeStore } = await import("../src/state/profile");
  workData(activeStore.value).value = { ...workData(activeStore.value).value, shells: [{ id: "s1", conversation_id: "c1", command: "kernel-bench --long", pid: 1, status: "running", running: true, exit_code: null, persistent: false, cwd: "/tmp", generation: 1, created_at: "" }] };
  const { register } = await import("../src/commands/dispatcher");
  register({ id: "kernel", title: "Show saved Python checkpoint", run: () => {} });
  register({ id: "kernel-action", title: "Restart kernel view", run: () => {} });

  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("kernel");
  await until(() => [...document.querySelectorAll(".palette-section")].length === 6);
  expect([...document.querySelectorAll(".palette-section")].map((s) => s.textContent)).toEqual(["Conversations", "Actions", "Running now", "Memory files", "Messages", "Diagnostics"]);
  const row = rows().find((r) => r.textContent?.includes("kernel notes"))!;
  expect(row.querySelector(".icon")).not.toBeNull();
  expect(row.querySelector(".lbl")!.textContent).toBe("kernel notes");
});

test("⌘K finds an empty conversation by title beyond the first two pages", async () => {
  const all = Array.from({ length: 100 }, (_, i) => conversation(`old-${i}`));
  all.push(conversation("empty", { title: "Tide charts", last_activity_at: undefined }));
  app.Conversations.mockImplementation(async (_p, _origin, _limit, cursor) => {
    const offset = Number(cursor);
    return { generation: 1, profile_id: "default", data: {
      conversations: all.slice(offset, offset + 50), next_cursor: offset < 100 ? String(offset + 50) : undefined,
    } };
  });
  const root = await mount();
  press("KeyK", { metaKey: true });
  await until(paletteInput);
  type("Tide charts");
  const hit = await until(() => rows().find((r) => r.textContent?.includes("Tide charts")));
  hit.click();
  await until(() => root.querySelector(".conversation-pane[aria-label='Tide charts']"));
  expect(app.Conversations).toHaveBeenCalledTimes(3);
});

test("an empty query lists needs-you, recent and running work; a running shell opens its conversation and panel", async () => {
  const unread = { seen: { messageId: 0, runId: "" }, known: { messageId: 5, runId: "", status: "" }, quiet: "", marks: ["reply:r9"] };
  localStorage.setItem("stead.attention.v1", JSON.stringify({ default: { c2: unread } }));
  const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
  conversations = [conversation("c1", { title: "core", last_activity_at: ago(5) }), conversation("c2", { title: "Astra review", last_activity_at: ago(40) }), conversation("c3", { title: "old", last_activity_at: ago(300) })];
  await mount();
  const { workData } = await import("../src/work/state");
  const { activeStore } = await import("../src/state/profile");
  const { panelStack } = await import("../src/panel/state");
  const data = workData(activeStore.value);
  data.value = {
    ...data.value,
    trees: [{ root_id: "c1", agents: [{ id: "a1", parent_id: "c1", depth: 1, name: "designer-fable", status: "running", model: "anthropic/claude-fable-5-2", tool_count: 3, elapsed_seconds: 30 }] }],
    shells: [{ id: "s1", conversation_id: "c3", command: "go test -race ./...", pid: 1, status: "running", running: true, exit_code: null, persistent: false, cwd: "/home/owner/projects/stead", generation: 1, created_at: "" }],
  };

  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  await until(() => rows().length === 5);
  expect([...document.querySelectorAll(".palette-section")].map((s) => s.textContent)).toEqual(["Needs you", "Recent", "Running now"]);
  expect(rows().map((r) => r.querySelector(".lbl")!.textContent)).toEqual(["Astra review", "core", "old", "designer-fable", "go test -race ./..."]);
  expect(rows()[1].querySelector(".r")!.textContent).toBe("5m");
  expect(rows()[4].querySelector(".id")!.textContent).toBe("~/projects/stead");

  rows()[4].click();
  await until(() => !paletteInput());
  expect(activeStore.value.selected.value).toBe("c3");
  expect(panelStack.value.at(-1)).toEqual({ kind: "shell", conversationId: "c3", shellId: "s1" });
});

test("every hidden surface has an entry: kernel, capabilities, host processes, compaction, theme, copy cwd, jump to latest", async () => {
  app.Info.mockImplementation(() =>
    Promise.resolve({ generation: 1, profile_id: "", data: { product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "model.set", "context", "context.compact", "kernel", "host.resources"] } }),
  );
  conversations = [conversation("c1", { title: "stead-dev", cwd: "/home/owner/projects/stead" })];
  const root = await mount();
  root.querySelector<HTMLButtonElement>('.conv-row[data-id="c1"]')!.click();
  await until(() => root.querySelector(".conversation-pane"));
  const { commandEntries } = await import("../src/palette/palette");
  const { activeStore } = await import("../src/state/profile");
  const selected = activeStore.value.conversations.value[0];
  const { pendingSelection } = await import("../src/picker/state");
  const pending = pendingSelection(activeStore.value, selected.id);
  const compact = (c: Conversation) => commandEntries("", c).find((e) => e.key === "cmd:compact")?.disabled;
  pending.value = { provider: "agy", model: "managed" };
  expect(compact(selected)).toMatch(/provider manages/i);
  pending.value = { provider: "anthropic", model: "standard" };
  expect(compact({ ...selected, model: { provider: "agy", model: "managed" } })).toBeUndefined();
  pending.value = null;
  const sections = Object.fromEntries(commandEntries("", selected).map((e) => [e.key.slice(4), { section: e.section, disabled: e.disabled }]));
  const want: [string, string][] = [
    ["kernel", "Diagnostics"],
    ["capabilities", "Diagnostics"],
    ["host-processes", "Diagnostics"],
    ["compact", "Actions"],
    ["theme", "Actions"],
    ["copy-cwd", "Actions"],
    ["latest", "Actions"],
    ["new", "Actions"],
    ["model", "Actions"],
    ["stop", "Actions"],
    ["agent", "Actions"],
  ];
  for (const [id, section] of want) {
    expect(sections[id]?.section, id).toBe(section);
  }
  for (const id of ["kernel", "capabilities", "host-processes", "compact", "theme", "copy-cwd", "latest"]) {
    expect(sections[id].disabled, id).toBeUndefined();
  }

  // Theme flips the theme on screen into an explicit choice.
  window.matchMedia = ((q: string) => ({ matches: q.includes("dark") })) as unknown as typeof window.matchMedia;
  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("toggle theme");
  await until(() => activeRow()?.textContent?.includes("Toggle light/dark theme"));
  press("Enter", { key: "Enter" });
  const { prefs } = await import("../src/state/prefs");
  expect(prefs.value.appearance).toBe("light");

  // Copy working directory writes the full path.
  const writeText = vi.fn(() => Promise.resolve());
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("copy working");
  await until(() => activeRow()?.textContent?.includes("Copy working directory"));
  press("Enter", { key: "Enter" });
  expect(writeText).toHaveBeenCalledWith("/home/owner/projects/stead");

  // Host processes opens the resources popover through its signal.
  press("KeyK", { metaKey: true });
  await until(() => paletteInput());
  type("host processes");
  await until(() => activeRow()?.textContent?.includes("Show host processes"));
  press("Enter", { key: "Enter" });
  const { hostOpen } = await import("../src/resources");
  expect(hostOpen.value).toBe(true);
  await until(() => document.querySelector(".hostpop"));
  hostOpen.value = false;
});
