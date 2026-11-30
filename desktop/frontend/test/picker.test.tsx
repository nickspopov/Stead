// FE-6 model picker: fuzzy filter, keyboard-only selection, thinking levels
// from the catalog, free text without levels, the pending underline until
// run.started, and a validation error that keeps the previous selection.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { CatalogModel, Envelope, ModelSelection } from "../src/bridge/types";
import { filterModels } from "../src/picker/fuzzy";
import { contextLabel, footer, ModelChips } from "../src/picker/picker";
import { resetPicker } from "../src/picker/state";
import { profileStore } from "../src/state/profile";

const models: CatalogModel[] = [
  { provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5", context_window: 200_000, input: ["text", "image"], reasoning: true, thinking_levels: ["low", "medium", "high"] },
  { provider: "anthropic", id: "claude-fable-5-1", name: "Claude Fable 5.1", context_window: 1_000_000, input: ["text"], reasoning: true, thinking_levels: ["low", "medium", "high", "max"] },
  { provider: "openai-codex", id: "gpt-6-astra", name: "Astra 6", context_window: 400_000, input: ["text"], reasoning: true, thinking_levels: ["minimal", "medium"] },
  { provider: "fake", id: "echo", name: "Echo", context_window: 8_000, input: ["text"], reasoning: false },
];
const current: ModelSelection = { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" };
const profileDefault: ModelSelection = { provider: "openai-codex", model: "gpt-6-astra" };

const handlers: ((e: Envelope) => void)[] = [];
const setModel = vi.fn();
let root: HTMLElement;

beforeEach(() => {
  handlers.length = 0;
  setModel.mockReset();
  setModel.mockImplementation((_p, rid: string, conv: string) =>
    Promise.resolve({ generation: 1, profile_id: "default", data: { request_id: rid, command_id: "c", type: "model.set", conversation_id: conv, status: "settled" } }),
  );
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Models: () => Promise.resolve({ generation: 1, profile_id: "", data: { models } }),
        SetModel: setModel,
      },
    },
  };
  adopt(1);
  resetPicker();
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

const flush = () => act(async () => {
  for (let i = 0; i < 5; i++) {
    await new Promise((r) => setTimeout(r, 0));
  }
});

async function mount() {
  await act(() => {
    render(<ModelChips store={profileStore("default")} conversationID="c1" current={current} profileDefault={profileDefault} />, root);
  });
}

const chip = (kind: "model" | "thinking") => root.querySelector<HTMLButtonElement>(`.chip-${kind}`)!;
const picker = () => root.querySelector<HTMLElement>(".picker");
const options = () => Array.from(root.querySelectorAll<HTMLElement>("[role=option]"));
const names = () => options().map((o) => o.querySelector(".picker-name")!.textContent);
const activeName = () => root.querySelector("[role=option][aria-selected=true] .picker-name")?.textContent;
const radios = () => Array.from(root.querySelectorAll<HTMLElement>("[role=radio]")).map((r) => r.textContent);

async function key(target: Element, k: string) {
  await act(() => {
    target.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
  });
  await flush();
}

async function type(target: HTMLInputElement, text: string) {
  await act(() => {
    target.value = text;
    target.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function open(kind: "model" | "thinking") {
  await act(() => chip(kind).click());
  await flush();
}

const fire = (e: Envelope) => act(() => handlers.forEach((fn) => fn(e)));
const runStarted = (conversation_id: string): Envelope => ({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "x:1", conversation_id, kind: "run.started" } });

test("fuzzy filter matches name, provider and id, grouped by provider", async () => {
  const flat = (q: string) => filterModels(models, q).flatMap((g) => g.models.map((m) => m.id));
  expect(flat("fable")).toEqual(["claude-fable-5-1"]); // name
  expect(flat("codex")).toEqual(["gpt-6-astra"]); // provider
  expect(flat("g6a")).toEqual(["gpt-6-astra"]); // id, as a subsequence
  expect(flat("anthropic opus")).toEqual(["claude-opus-5-5"]); // every token must match
  expect(flat("op")[0]).toBe("gpt-6-astra"); // a prefix ("openai-codex") ranks above a mid-word match
  expect(flat("zzz")).toEqual([]);
  expect(filterModels(models, "").map((g) => g.provider)).toEqual(["anthropic", "fake", "openai-codex"]);

  await mount();
  await open("model");
  // Empty query: current and profile default pinned on top, then every model.
  expect(Array.from(root.querySelectorAll(".picker-pin")).map((p) => p.textContent)).toEqual(["Current", "Default"]);
  expect(names().slice(0, 2)).toEqual(["Claude Opus 5.5", "Astra 6"]);
  await type(root.querySelector<HTMLInputElement>(".picker-search")!, "astra");
  expect(names()).toEqual(["Astra 6"]);
  expect(Array.from(root.querySelectorAll("[role=group]")).map((g) => g.getAttribute("aria-label"))).toEqual(["openai-codex"]);
  const row = options()[0];
  expect(row.querySelector(".picker-id")!.textContent).toBe("openai-codex/gpt-6-astra");
  expect(row.querySelector(".picker-context")!.textContent).toBe("400k");
  expect(row.querySelector(".picker-reasoning")).not.toBeNull();
  expect(row.querySelector(".picker-image")).toBeNull();
  expect(root.querySelector(".picker-footer")!.textContent).toBe(footer);
  expect([contextLabel(200_000), contextLabel(1_000_000), contextLabel(8_000)]).toEqual(["200k", "1M", "8k"]);
});

test("keyboard-only selection: type, arrows, Enter; Esc closes and returns focus", async () => {
  await mount();
  await open("model");
  const search = root.querySelector<HTMLInputElement>(".picker-search")!;
  expect(document.activeElement).toBe(search);
  await key(search, "Escape");
  expect(picker()).toBeNull();
  expect(document.activeElement).toBe(chip("model"));

  await open("model");
  const input = root.querySelector<HTMLInputElement>(".picker-search")!;
  await type(input, "claude");
  expect(activeName()).toBe("Claude Opus 5.5");
  await key(input, "ArrowDown");
  expect(activeName()).toBe("Claude Fable 5.1");
  expect(input.getAttribute("aria-activedescendant")).toBe(root.querySelector("[role=option][aria-selected=true]")!.id);
  await key(input, "ArrowUp");
  await key(input, "ArrowUp"); // wraps
  expect(activeName()).toBe("Claude Fable 5.1");
  await key(input, "Enter");
  expect(setModel).toHaveBeenCalledTimes(1);
  expect(setModel.mock.calls[0]).toEqual(["default", expect.stringMatching(/^desktop-/), "c1", "anthropic", "claude-fable-5-1", "medium"]);
  expect(picker()).toBeNull();
  expect(document.activeElement).toBe(chip("model"));
});

test("thinking levels come from the catalog of the highlighted model", async () => {
  await mount();
  await open("thinking");
  expect(radios()).toEqual(["low", "medium", "high"]);
  const checked = root.querySelector<HTMLElement>("[role=radio][aria-checked=true]")!;
  expect(checked.textContent).toBe("medium");
  expect(document.activeElement).toBe(checked);
  await key(checked, "ArrowRight");
  expect(root.querySelector("[role=radio][aria-checked=true]")!.textContent).toBe("high");
  expect(document.activeElement!.textContent).toBe("high");

  const search = root.querySelector<HTMLInputElement>(".picker-search")!;
  await type(search, "astra");
  expect(radios()).toEqual(["minimal", "medium"]);
  // "high" is not a level of Astra: nothing checked, empty keeps the current level.
  expect(root.querySelector("[role=radio][aria-checked=true]")).toBeNull();
  await key(root.querySelector("[role=radiogroup]")!, "ArrowRight");
  expect(root.querySelector("[role=radio][aria-checked=true]")!.textContent).toBe("minimal");
  await key(document.activeElement!, "Enter");
  expect(setModel.mock.calls[0].slice(3)).toEqual(["openai-codex", "gpt-6-astra", "minimal"]);
});

test("free text thinking when the catalog reports no levels", async () => {
  await mount();
  await open("model");
  await type(root.querySelector<HTMLInputElement>(".picker-search")!, "echo");
  expect(root.querySelector("[role=radiogroup]")).toBeNull();
  const thinking = root.querySelector<HTMLInputElement>("input[aria-label=Thinking]")!;
  expect(thinking.value).toBe("medium");
  await type(thinking, "  max ");
  await key(thinking, "Enter");
  expect(setModel.mock.calls[0].slice(3)).toEqual(["fake", "echo", "max"]);
});

test("the pending selection is underlined until run.started of its conversation", async () => {
  await mount();
    await open("model");
  const search = root.querySelector<HTMLInputElement>(".picker-search")!;
  await type(search, "fable");
  await key(search, "Enter");

  expect(chip("model").textContent).toBe("claude-fable-5-1");
  expect(chip("thinking").textContent).toBe("medium");
  expect(chip("model").classList.contains("pending")).toBe(true);

  await fire(runStarted("c2"));
  await fire({ ...runStarted("c1"), profile_id: "other" });
  expect(chip("model").classList.contains("pending")).toBe(true);

  await fire(runStarted("c1"));
    expect(chip("model").classList.contains("pending")).toBe(false);
  // The parent re-renders with the daemon's selection after the run starts.
  expect(chip("model").textContent).toBe("claude-opus-5-5");
});

test("a validation error stays inline and keeps the previous selection", async () => {
  await mount();
  await open("model");
  let search = root.querySelector<HTMLInputElement>(".picker-search")!;
  await type(search, "fable");
  await key(search, "Enter");
  expect(chip("model").textContent).toBe("claude-fable-5-1");

  setModel.mockImplementation(() => Promise.reject(JSON.stringify({ code: "invalid_argument", message: 'unknown thinking level "max"', retryable: false })));
  await open("model");
  search = root.querySelector<HTMLInputElement>(".picker-search")!;
  await type(search, "echo");
  await type(root.querySelector<HTMLInputElement>("input[aria-label=Thinking]")!, "max");
  await key(search, "Enter");

  expect(picker()).not.toBeNull();
  expect(root.querySelector("[role=alert]")!.textContent).toBe('unknown thinking level "max"');
  expect(chip("model").textContent).toBe("claude-fable-5-1");
  expect(chip("model").classList.contains("pending")).toBe(true);

  // A rejected attempt is not retried under its request id.
  await key(search, "Enter");
  expect(setModel.mock.calls[2][1]).not.toBe(setModel.mock.calls[1][1]);
});
