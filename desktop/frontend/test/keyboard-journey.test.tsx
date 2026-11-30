// FE-11: keyboard-only journey. Done check: open the picker, change the
// model, send, expand a step, back to the draft, with keys only (Tab is
// emulated in DOM order, as WebKit does natively). ⌘↑/⌘↓ stay native inside
// the textarea; only one model picker is open at a time.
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
const activeRow = () => document.querySelector<HTMLElement>(".palette-row.active");

const focusable = 'button:not([disabled]), [href], input:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';
/** shiftTab moves focus to the previous focusable element in document order, like the browser. */
function shiftTab() {
  const all = [...document.querySelectorAll<HTMLElement>(focusable)];
  all[all.indexOf(document.activeElement as HTMLElement) - 1]?.focus();
}

test("keyboard-only: picker → model → send → expand step → back to the draft", async () => {
  conversations = [conversation("c1", { title: "stead-dev" }), conversation(mainID, { title: "inbox" })];
  await mount();

  // Open the conversation from the palette.
  press("KeyK", { metaKey: true });
  await until(() => document.activeElement === paletteInput());
  type("inbox");
  await until(() => activeRow()?.textContent?.includes("inbox"));
  press("Enter", { key: "Enter" });
  await until(() => document.querySelector('.transcript-scroll .item[data-id="102"]'));

  // ⌘L focuses the composer; the context gauge shows the share of the input limit.
  press("KeyL", { metaKey: true });
  const area = await until(() => document.activeElement instanceof HTMLTextAreaElement && (document.activeElement as HTMLTextAreaElement));
  expect(await until(() => document.querySelector(".context-gauge")?.textContent === "76%" && document.querySelector(".context-gauge"))).toBeTruthy();

  // ⌘⇧M → ↓ → Enter changes the model; focus returns to the textarea.
  press("KeyM", { metaKey: true, shiftKey: true });
  await until(() => document.activeElement?.classList.contains("picker-search"));
  type("astra");
  await until(() => document.querySelector("[role=option][aria-selected=true] .picker-name")?.textContent === "Astra 6");
  press("Enter", { key: "Enter" });
  await until(() => app.SetModel.mock.calls.length === 1 && !document.querySelector(".picker"));
  expect(app.SetModel.mock.calls[0].slice(2)).toEqual([mainID, "openai-codex", "gpt-6-astra", "medium"]);
  expect(document.activeElement).toBe(area);

  // ⌘↑/⌘↓ are native editing keys inside the textarea: not prevented, no conversation switch.
  for (const code of ["ArrowUp", "ArrowDown"]) {
    expect(press(code, { key: code, metaKey: true }).defaultPrevented).toBe(false);
  }
  expect(document.activeElement).toBe(area);

  // Type and send with Enter; sending returns a reader to the bottom (FOLLOWING).
  const { reading, readingKey } = await import("../src/transcript/reading");
  const scroll = reading(readingKey("default", mainID));
  scroll.read();
  type("hello");
  press("Enter", { key: "Enter" });
  expect(scroll.mode.value).toBe("following");
  await until(() => app.Submit.mock.calls.length === 1);
  expect(app.Submit.mock.calls[0].slice(2, 5)).toEqual([mainID, "hello", "follow_up"]);
  await until(() => area.value === "");

  // A new draft, then Shift+Tab up to a collapsed step, → expands it, ← collapses.
  type("draft in progress");
  for (let i = 0; i < 200 && !document.activeElement?.matches('.step-summary[aria-expanded="false"]'); i++) {
    shiftTab();
  }
  expect(document.activeElement!.matches(".step-summary")).toBe(true);
  const call = (document.activeElement as HTMLElement).dataset.call;
  // Opening moves the summary into the card; focus stays on it.
  const step = () => (document.activeElement?.matches(`.step-summary[data-call="${call}"]`) ? (document.activeElement as HTMLButtonElement) : null);
  press("ArrowRight", { key: "ArrowRight" });
  await until(() => step() && step()!.getAttribute("aria-expanded") === "true");
  press("ArrowLeft", { key: "ArrowLeft" });
  await until(() => step() && step()!.getAttribute("aria-expanded") === "false");
  // ⌥→ expands every step of the focused step's run, across its rail segments.
  const steps = () => document.querySelectorAll(`.rg[data-run="${step()!.closest(".rg")!.getAttribute("data-run")}"] .step-summary`);
  expect(steps().length).toBeGreaterThan(1);
  press("ArrowRight", { key: "ArrowRight", altKey: true });
  await until(() => [...steps()].every((s) => s.getAttribute("aria-expanded") === "true"));

  // ⌘L returns to the draft, intact.
  press("KeyL", { metaKey: true });
  expect(document.activeElement).toBe(area);
  expect(area.value).toBe("draft in progress");
});

test("only one model picker is open at a time", async () => {
  conversations = [conversation("c1", { title: "stead-dev" })];
  const root = await mount();
  root.querySelector<HTMLButtonElement>('.conv-row[data-id="c1"]')!.click();
  const chip = await until(() => root.querySelector<HTMLButtonElement>(".chip-thinking"));
  chip.click();
  await until(() => root.querySelectorAll(".picker").length === 1);
  press("KeyM", { metaKey: true, shiftKey: true });
  await until(() => document.activeElement?.classList.contains("picker-search"));
  await new Promise((r) => setTimeout(r, 20));
  expect(root.querySelectorAll(".picker").length).toBe(1);
  expect(chip.getAttribute("aria-expanded")).toBe("false");
});
