// FE-6 model picker: fuzzy filter, keyboard-only selection, effort levels
// from the catalog, honest refusal of a switch the model cannot take,
// dismissal by Escape from anywhere and by an outside press that is consumed,
// the pending underline until run.started, and a validation error that keeps
// the previous selection.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { CatalogModel, ContextSize, Envelope, ModelSelection } from "../src/bridge/types";
import { filterModels } from "../src/picker/fuzzy";
import { contextLabel, contextScope, footer, ModelChips, Picker } from "../src/picker/picker";
import { answerMs, change, chooseContextSize, contextSizes, loadContextSizes, outcomeOf, pendingSelection, resetPicker } from "../src/picker/state";
import { profileStore } from "../src/state/profile";

const models: CatalogModel[] = [
  { provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5", context_window: 200_000, input: ["text", "image"], reasoning: true, thinking_levels: ["low", "medium", "high"] },
  { provider: "anthropic", id: "claude-fable-5-1", name: "Claude Fable 5.1", context_window: 1_000_000, input: ["text"], reasoning: true, thinking_levels: ["low", "medium", "high", "max"] },
  { provider: "openai-codex", id: "gpt-6-astra", name: "Astra 6", context_window: 400_000, input: ["text"], reasoning: true, thinking_levels: ["minimal", "medium"] },
  { provider: "fake", id: "echo", name: "Echo", context_window: 8_000, input: ["text"], reasoning: false },
  { provider: "fake", id: "think", name: "Think", context_window: 32_000, input: ["text"], reasoning: true },
];
const current: ModelSelection = { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" };
const profileDefault: ModelSelection = { provider: "openai-codex", model: "gpt-6-astra" };

const handlers: ((e: Envelope) => void)[] = [];
const setModel = vi.fn();
const getSizes = vi.fn();
const setSize = vi.fn();
let root: HTMLElement;
const sizes = (...list: ContextSize[]) => Promise.resolve({ generation: 1, profile_id: "default", data: { models: list } });

beforeEach(() => {
  handlers.length = 0;
  setModel.mockReset();
  setModel.mockImplementation((_p, rid: string, conv: string) =>
    Promise.resolve({ generation: 1, profile_id: "default", data: { request_id: rid, command_id: "c", type: "model.set", conversation_id: conv, status: "settled" } }),
  );
  getSizes.mockReset();
  getSizes.mockImplementation(() => sizes());
  setSize.mockReset();
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Models: () => Promise.resolve({ generation: 1, profile_id: "", data: { models } }),
        SetModel: setModel,
        ContextSizes: getSizes,
        SetContextSize: setSize,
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

async function mount(selection: ModelSelection = current) {
  await act(() => {
    render(
      <div class="composer">
        <textarea aria-label="Draft" />
        <ModelChips store={profileStore("default")} conversationID="c1" current={selection} profileDefault={profileDefault} />
      </div>,
      root,
    );
  });
}

const chip = (kind: "model" | "thinking") => root.querySelector<HTMLButtonElement>(`.chip-${kind}`)!;
const picker = () => root.querySelector<HTMLElement>(".picker");
const options = () => Array.from(root.querySelectorAll<HTMLElement>("[role=option]"));
const names = () => options().map((o) => o.querySelector(".picker-name")!.textContent);
const activeName = () => root.querySelector("[role=option][aria-selected=true] .picker-name")?.textContent;
const radios = () => Array.from(root.querySelectorAll<HTMLElement>("[role=radio]")).map((r) => r.textContent);
const radio = (level: string) => root.querySelector<HTMLElement>(`[role=radio][data-level="${level}"]`)!;
const checkedLevel = () => root.querySelector("[role=radio][aria-checked=true]")?.textContent;
const draft = () => root.querySelector<HTMLTextAreaElement>("textarea")!;
const search = () => root.querySelector<HTMLInputElement>(".picker-search")!;
const alert = () => root.querySelector("[role=alert]")?.textContent;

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

const press = async (target: Element) => {
  // A real press: pointerdown, mousedown, pointerup, mouseup, click.
  await act(() => {
    const init = { bubbles: true, cancelable: true, composed: true };
    target.dispatchEvent(new (window.PointerEvent ?? MouseEvent)("pointerdown", init));
    target.dispatchEvent(new MouseEvent("mousedown", init));
    target.dispatchEvent(new (window.PointerEvent ?? MouseEvent)("pointerup", init));
    target.dispatchEvent(new MouseEvent("mouseup", init));
    target.dispatchEvent(new MouseEvent("click", init));
  });
  await flush();
};

test("fuzzy filter matches name, provider and id, grouped by provider", async () => {
  const flat = (q: string) => filterModels(models, q).flatMap((g) => g.models.map((m) => m.id));
  expect(flat("fable")).toEqual(["claude-fable-5-1"]); // name
  expect(flat("codex")).toEqual(["gpt-6-astra"]); // provider
  expect(flat("g6a")).toEqual(["gpt-6-astra"]); // id, as a subsequence
  expect(flat("anthropic opus")).toEqual(["claude-opus-5-5"]); // every token must match
  expect(flat("op")[0]).toBe("gpt-6-astra"); // a prefix ("openai-codex") ranks above a mid-word match
  expect(flat("zzz")).toEqual([]);
  expect(filterModels(models, "").map((g) => g.provider)).toEqual(["anthropic", "fake", "openai-codex"]);
  expect([contextLabel(200_000), contextLabel(1_000_000), contextLabel(8_000)]).toEqual(["200k", "1M", "8k"]);
});

test("every model is listed once; the current one is checked and highlighted, the default tagged", async () => {
  await mount();
  await open("model");
  expect(names()).toEqual(["Claude Opus 5.5", "Claude Fable 5.1", "Echo", "Think", "Astra 6"]);
  const checked = options().filter((o) => o.getAttribute("aria-checked") === "true");
  expect(checked.map((o) => o.querySelector(".picker-name")!.textContent)).toEqual(["Claude Opus 5.5"]);
  expect(checked[0].querySelector(".picker-check svg")).not.toBeNull();
  expect(activeName()).toBe("Claude Opus 5.5");
  expect(Array.from(root.querySelectorAll(".picker-tag")).map((t) => t.closest("[role=option]")!.querySelector(".picker-name")!.textContent)).toEqual(["Astra 6"]);
  expect(root.querySelectorAll(".picker-pin").length).toBe(0);
  expect(Array.from(root.querySelectorAll("[role=group]")).map((g) => g.getAttribute("aria-label"))).toEqual(["anthropic", "fake", "openai-codex"]);
  await type(search(), "astra");
  expect(names()).toEqual(["Astra 6"]);
  const row = options()[0];
  expect(row.querySelector(".picker-id")!.textContent).toBe("gpt-6-astra");
  expect(row.querySelector(".picker-context")!.textContent).toBe("400k");
  expect(root.querySelector(".picker-footer")!.textContent).toBe(footer);
  await type(search(), "zzz");
  expect(root.querySelector(".picker-empty")!.textContent).toBe("No matching models");
});

test("a current model missing from the catalog is still listed once and checked", async () => {
  await mount({ provider: "anthropic", model: "retired-1", thinking: "high" });
  await open("model");
  expect(names()).toEqual(["retired-1", "Claude Opus 5.5", "Claude Fable 5.1", "Echo", "Think", "Astra 6"]);
  expect(root.querySelector("[role=option][aria-checked=true] .picker-name")!.textContent).toBe("retired-1");
});

test("keyboard-only selection: type, arrows, Enter; Esc closes without a change and returns to the draft", async () => {
  await mount();
  await open("model");
  expect(document.activeElement).toBe(search());
  await key(search(), "Escape");
  expect(picker()).toBeNull();
  expect(setModel).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(draft());

  await open("model");
  const input = search();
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
  expect(document.activeElement).toBe(draft());
});

test("Escape closes from anywhere, even with focus outside the picker", async () => {
  await mount();
  await open("model");
  await act(() => (document.activeElement as HTMLElement).blur());
  expect(document.activeElement).toBe(document.body);
  await key(document.body, "Escape");
  expect(picker()).toBeNull();
  expect(setModel).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(draft());
});

test("an outside press closes without a change and does not reach what is under it", async () => {
  const beneath = vi.fn();
  const button = document.createElement("button");
  button.addEventListener("click", beneath);
  button.addEventListener("mousedown", beneath);
  document.body.appendChild(button);
  try {
    await mount();
    await open("model");
    await key(search(), "ArrowDown"); // a highlighted but unapplied row
    await press(button);
    expect(picker()).toBeNull();
    expect(beneath).not.toHaveBeenCalled();
    expect(setModel).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(draft());
    // The next press is an ordinary one.
    await press(button);
    expect(beneath).toHaveBeenCalledTimes(2);
  } finally {
    button.remove();
  }
});

test("a press on the open chip only closes the picker; a press inside keeps it open", async () => {
  await mount();
  await open("thinking");
  await press(root.querySelector(".picker-provider")!);
  expect(picker()).not.toBeNull();
  await press(chip("thinking"));
  expect(picker()).toBeNull();
  await press(chip("model"));
  expect(picker()).not.toBeNull(); // closed, so this press opens it
  await press(chip("model"));
  expect(picker()).toBeNull();
  expect(setModel).not.toHaveBeenCalled();
});

test("effort levels come from the catalog of the highlighted model; a click applies one", async () => {
  await mount();
  await open("thinking");
  expect(radios()).toEqual(["low", "medium", "high"]);
  expect(checkedLevel()).toBe("medium");
  expect(document.activeElement).toBe(radio("medium"));
  await key(radio("medium"), "ArrowRight");
  expect(checkedLevel()).toBe("high");
  expect(document.activeElement).toBe(radio("high"));
  expect(setModel).not.toHaveBeenCalled(); // arrows move, they do not apply

  await type(search(), "fable");
  expect(radios()).toEqual(["low", "medium", "high", "max"]);
  await act(() => radio("max").click());
  await flush();
  expect(setModel.mock.calls[0].slice(3)).toEqual(["anthropic", "claude-fable-5-1", "max"]);
  expect(picker()).toBeNull();
});

test("reapplying the current model and effort sends nothing", async () => {
  await mount();
  await open("thinking");
  await act(() => radio("medium").click());
  await flush();
  expect(picker()).toBeNull();
  expect(setModel).not.toHaveBeenCalled();
});

test("a model that lacks the current effort asks for one of its own levels instead of guessing", async () => {
  await mount({ ...current, thinking: "high" });
  await open("model");
  await type(search(), "astra");
  expect(radios()).toEqual(["minimal", "medium"]);
  expect(checkedLevel()).toBeUndefined();
  await key(search(), "Enter");
  expect(setModel).not.toHaveBeenCalled();
  expect(picker()).not.toBeNull();
  expect(alert()).toBe("Astra 6 has no “high” effort. Choose one of its levels.");
  expect(document.activeElement).toBe(radio("minimal"));
  await key(radio("minimal"), "ArrowRight");
  expect(checkedLevel()).toBe("minimal");
  expect(alert()).toBeUndefined();
  await key(document.activeElement!, "Enter");
  expect(setModel.mock.calls[0].slice(3)).toEqual(["openai-codex", "gpt-6-astra", "minimal"]);
});

test("a model without effort says so and is refused while the conversation has an effort", async () => {
  await mount();
  await open("model");
  await type(search(), "echo");
  expect(root.querySelector("[role=radiogroup]")).toBeNull();
  expect(root.querySelector(".picker-thinking input")).toBeNull();
  expect(root.querySelector(".picker-muted")!.textContent).toBe("Not adjustable for this model");
  await act(() => options()[0].click());
  await flush();
  expect(setModel).not.toHaveBeenCalled();
  expect(alert()).toContain("a model change keeps the current effort (medium)");
  render(null, root);

  await mount({ provider: "anthropic", model: "claude-opus-5-5" });
  await open("model");
  await type(search(), "echo");
  await key(search(), "Enter");
  expect(setModel.mock.calls[0].slice(3)).toEqual(["fake", "echo", ""]);
});

test("a reasoning model whose levels the catalog does not report takes a typed effort", async () => {
  await mount();
  await open("model");
  await type(search(), "think");
  const effort = root.querySelector<HTMLInputElement>(".picker-effort-input")!;
  expect(effort.value).toBe("medium");
  await type(effort, "  max ");
  await key(effort, "Enter");
  expect(setModel.mock.calls[0].slice(3)).toEqual(["fake", "think", "max"]);
});

test("the pending selection is underlined until run.started of its conversation", async () => {
  await mount();
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter");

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
  await type(search(), "fable");
  await key(search(), "Enter");
  expect(chip("model").textContent).toBe("claude-fable-5-1");

  setModel.mockImplementation(() => Promise.reject(JSON.stringify({ code: "invalid_argument", message: 'unknown thinking level "max"', retryable: false })));
  await open("model");
  await type(search(), "think");
  await type(root.querySelector<HTMLInputElement>(".picker-effort-input")!, "max");
  await key(search(), "Enter");

  expect(picker()).not.toBeNull();
  expect(alert()).toBe('unknown thinking level "max"');
  expect(chip("model").textContent).toBe("claude-fable-5-1");
  expect(chip("model").classList.contains("pending")).toBe(true);

  // A rejected attempt is not retried under its request id.
  await key(search(), "Enter");
  expect(setModel.mock.calls[2][1]).not.toBe(setModel.mock.calls[1][1]);
});

test("focus handed to another surface stays there: onClose says not to refocus", async () => {
  const elsewhere = document.createElement("button");
  document.body.appendChild(elsewhere);
  try {
    await mount();
    await open("model");
    await act(() => elsewhere.focus());
    await flush();
    expect(picker()).toBeNull();
    expect(document.activeElement).toBe(elsewhere);

    // The contract the composer's own picker relies on.
    const onClose = vi.fn();
    await act(() => {
      render(<Picker store={profileStore("default")} conversationID="c1" current={current} profileDefault={profileDefault} onClose={onClose} />, root);
    });
    await flush();
    await act(() => elsewhere.focus());
    expect(onClose.mock.calls).toEqual([[false]]);
    render(null, root);
    onClose.mockReset();
    await act(() => {
      render(<Picker store={profileStore("default")} conversationID="c1" current={current} profileDefault={profileDefault} onClose={onClose} />, root);
    });
    await flush();
    await key(search(), "Escape");
    expect(onClose.mock.calls).toEqual([[true]]);
  } finally {
    elsewhere.remove();
  }
});

function deferred() {
  let resolve!: (v: unknown) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise((res, rej) => ((resolve = res), (reject = rej)));
  return { promise, resolve, reject };
}

test("a change still sending when the picker closes reports its failure on the chip and in the reopened picker", async () => {
  await mount();
  const first = deferred();
  setModel.mockImplementationOnce(() => first.promise);
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter");
  expect(setModel).toHaveBeenCalledTimes(1);
  expect(picker()).not.toBeNull();
  await key(search(), "Escape"); // dismissed mid-request
  expect(picker()).toBeNull();
  expect(chip("model").classList.contains("applying")).toBe(true);
  expect(chip("model").getAttribute("aria-description")).toBe("Changing to claude-fable-5-1 · medium…");

  await act(async () => first.reject(JSON.stringify({ code: "unavailable", message: "daemon unavailable", retryable: true })));
  await flush();
  expect(chip("model").classList.contains("applying")).toBe(false);
  expect(chip("model").classList.contains("unresolved")).toBe(true);
  expect(chip("model").getAttribute("aria-description")).toBe("Not changed to claude-fable-5-1 · medium: daemon unavailable");
  expect(chip("model").textContent).toBe("claude-opus-5-5"); // nothing was accepted

  // Reopened: the result is shown and the failed change is highlighted, so Enter retries it under the same request id.
  await open("model");
  expect(alert()).toBe("daemon unavailable");
  expect(activeName()).toBe("Claude Fable 5.1");
  expect(chip("model").classList.contains("unresolved")).toBe(false);
  await key(search(), "Enter");
  expect(setModel).toHaveBeenCalledTimes(2);
  expect(setModel.mock.calls[1][1]).toBe(setModel.mock.calls[0][1]);
  expect(setModel.mock.calls[1].slice(3)).toEqual(["anthropic", "claude-fable-5-1", "medium"]);
  expect(picker()).toBeNull();
  expect(chip("model").textContent).toBe("claude-fable-5-1");
  expect(chip("model").classList.contains("pending")).toBe(true);
  expect(chip("model").getAttribute("aria-description")).toBeNull();
});

test("a change accepted after the picker closed becomes the pending selection; a seen failure clears on close", async () => {
  await mount();
  const first = deferred();
  setModel.mockImplementationOnce((_p, rid: string, conv: string) =>
    first.promise.then(() => ({ generation: 1, profile_id: "default", data: { request_id: rid, command_id: "c", type: "model.set", conversation_id: conv, status: "settled" } })),
  );
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter");
  await press(document.body);
  expect(picker()).toBeNull();
  await act(async () => first.resolve(null));
  await flush();
  expect(chip("model").textContent).toBe("claude-fable-5-1");
  expect(chip("model").classList.contains("pending")).toBe(true);
  expect(chip("model").classList.contains("applying")).toBe(false);

  setModel.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "invalid_argument", message: "nope", retryable: false })));
  await open("model");
  await type(search(), "astra");
  await key(search(), "Enter");
  expect(alert()).toBe("nope"); // shown while open
  await key(search(), "Escape");
  expect(chip("model").classList.contains("unresolved")).toBe(false); // already seen
  await open("model");
  expect(alert()).toBeUndefined();
});

// A daemon that, like the host, answers a request id it has seen with its old receipt and applies nothing.
function deduplicatingDaemon() {
  const seen = new Map<string, string>();
  let actual = "claude-opus-5-5";
  setModel.mockImplementation((_p, rid: string, conv: string, _provider: string, model: string) => {
    if (!seen.has(rid)) {
      seen.set(rid, model);
      actual = model;
    }
    return Promise.resolve({ generation: 1, profile_id: "default", data: { request_id: rid, command_id: "c", type: "model.set", conversation_id: conv, status: "settled" } });
  });
  return { actual: () => actual };
}

const A: ModelSelection = { provider: "anthropic", model: "claude-fable-5-1", thinking: "medium" };
const B: ModelSelection = { provider: "openai-codex", model: "gpt-6-astra", thinking: "medium" };

test("A, then /model B, then A again: each accepted change gets its own request id and A ends active", async () => {
  const daemon = deduplicatingDaemon();
  await mount();
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter"); // A from the picker
  await act(async () => void (await change(profileStore("default"), "c1", B))); // the exact /model path
  expect(chip("model").textContent).toBe("gpt-6-astra");
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter"); // A again
  const ids = setModel.mock.calls.map((c) => c[1]);
  expect(new Set(ids).size).toBe(3);
  expect(setModel.mock.calls.map((c) => c[4])).toEqual(["claude-fable-5-1", "gpt-6-astra", "claude-fable-5-1"]);
  expect(daemon.actual()).toBe("claude-fable-5-1");
  expect(chip("model").textContent).toBe("claude-fable-5-1");
});

test("a request id is reused only to retry the same unresolved change", async () => {
  const store = profileStore("default");
  const retryable = () => Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon unavailable", retryable: true }));
  setModel.mockImplementationOnce(retryable).mockImplementationOnce(retryable);
  await act(async () => void (await change(store, "c1", A)));
  expect(outcomeOf(store, "c1").value).toMatchObject({ status: "failed", requestID: setModel.mock.calls[0][1] });
  await act(async () => void (await change(store, "c1", A))); // same change, still unresolved: same id
  expect(setModel.mock.calls[1][1]).toBe(setModel.mock.calls[0][1]);
  await act(async () => void (await change(store, "c1", { ...A, thinking: "high" }))); // a different change: new id
  expect(setModel.mock.calls[2][1]).not.toBe(setModel.mock.calls[0][1]);
  expect(outcomeOf(store, "c1").value).toBeNull();
  await act(async () => void (await change(store, "c1", A))); // the abandoned retry is not revived
  expect(setModel.mock.calls[3][1]).not.toBe(setModel.mock.calls[0][1]);
  expect(new Set(setModel.mock.calls.map((c) => c[1])).size).toBe(3);

  // A rejection keeps no id either.
  setModel.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "invalid_argument", message: "no", retryable: false })));
  await act(async () => void (await change(store, "c1", B)));
  expect(outcomeOf(store, "c1").value).toMatchObject({ status: "failed", requestID: undefined });
  await act(async () => void (await change(store, "c1", B)));
  expect(setModel.mock.calls[5][1]).not.toBe(setModel.mock.calls[4][1]);
});

test("an older change that settles late neither shows its result nor replaces a newer accepted one", async () => {
  const store = profileStore("default");
  const late = deferred();
  setModel.mockImplementationOnce(() => late.promise);
  let first!: Promise<unknown>;
  await act(async () => {
    first = change(store, "c1", A);
  });
  await act(async () => void (await change(store, "c1", B)));
  expect(pendingSelection(store, "c1").value).toEqual(B);
  await act(async () => {
    late.resolve({ generation: 1, profile_id: "default", data: { request_id: "x", command_id: "c", type: "model.set", conversation_id: "c1", status: "settled" } });
    await first;
  });
  expect(pendingSelection(store, "c1").value).toEqual(B);
  expect(outcomeOf(store, "c1").value).toBeNull();

  const failing = deferred();
  setModel.mockImplementationOnce(() => failing.promise);
  await act(async () => {
    first = change(store, "c1", A);
  });
  await act(async () => void (await change(store, "c1", B)));
  await act(async () => {
    failing.reject(JSON.stringify({ code: "unavailable", message: "late failure", retryable: true }));
    await first;
  });
  expect(outcomeOf(store, "c1").value).toBeNull();
});

test("reopened while the change is still sending: the picker shows it, then its late result, and clears only what it showed", async () => {
  await mount();
  const first = deferred();
  setModel.mockImplementationOnce(() => first.promise);
  await open("model");
  await type(search(), "fable");
  await key(search(), "Enter");
  await key(search(), "Escape");
  await open("model"); // before the daemon answers
  expect(root.querySelector(".picker [role=status]")!.textContent).toBe("Changing to claude-fable-5-1 · medium…");
  expect(activeName()).toBe("Claude Fable 5.1");
  await key(search(), "Enter"); // no second request while the first is unresolved
  expect(setModel).toHaveBeenCalledTimes(1);
  await act(async () => first.reject(JSON.stringify({ code: "unavailable", message: "daemon unavailable", retryable: true })));
  await flush();
  expect(alert()).toBe("daemon unavailable"); // the late result reaches the open picker
  expect(root.querySelector(".picker [role=status]")).toBeNull();
  await key(search(), "Escape");
  expect(chip("model").classList.contains("unresolved")).toBe(false); // seen

  // Closed again before the answer: an unseen result stays for the chip.
  const second = deferred();
  setModel.mockImplementationOnce(() => second.promise);
  await open("model");
  await type(search(), "astra");
  await key(search(), "Enter");
  await key(search(), "Escape");
  await open("model");
  await key(search(), "Escape"); // closed while still sending: nothing to clear
  await act(async () => second.reject(JSON.stringify({ code: "unavailable", message: "still down", retryable: true })));
  await flush();
  expect(chip("model").classList.contains("unresolved")).toBe(true);
  expect(chip("model").getAttribute("aria-description")).toBe("Not changed to gpt-6-astra · medium: still down");
});

test("an unknown outcome is labelled unconfirmed, not as a failure", async () => {
  await mount();
  await act(() => {
    outcomeOf(profileStore("default"), "c1").value = { selection: A, status: "unknown", message: "Outcome unknown. Press Enter to try again; the same request id will not apply twice.", requestID: "r1" };
  });
  expect(chip("model").getAttribute("aria-description")).toBe(
    "Unconfirmed change to claude-fable-5-1 · medium: Outcome unknown. Press Enter to try again; the same request id will not apply twice.",
  );
  await open("model");
  expect(activeName()).toBe("Claude Fable 5.1");
  await key(search(), "Enter");
  expect(setModel.mock.calls[0][1]).toBe("r1"); // the retry of that same change reuses its id
  expect(outcomeOf(profileStore("default"), "c1").value).toBeNull();
});

const astra = (over: Partial<ContextSize> = {}): ContextSize => ({ provider: "openai-codex", model: "gpt-6-astra", current: 400_000, standard: 400_000, maximum: 872_000, price_above: 400_000, price_note: "Twice the price above 400k.", ...over });
const onAstra: ModelSelection = { provider: "openai-codex", model: "gpt-6-astra", thinking: "medium" };
const sizeRow = () => root.querySelector<HTMLElement>(".picker-set:not(.picker-thinking)");
const segments = () => Array.from(sizeRow()!.querySelectorAll<HTMLButtonElement>("[role=radio]"));
const labels = () => segments().map((b) => `${b.textContent}${b.getAttribute("aria-checked") === "true" ? "*" : ""}`);
const rowLabel = (id: string) => options().find((o) => o.textContent!.includes(id))!.querySelector(".picker-context")!.textContent;

const scopes = () => Array.from(root.querySelectorAll(".picker-scope")).map((n) => n.textContent);
const price = () => sizeRow()!.querySelector<HTMLButtonElement>(".picker-price button");

test("a model with two context sizes has a Context row; each row names its scope; other models have none", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  await mount();
  await open("model");
  expect(sizeRow()).toBeNull();
  expect(root.querySelector(".picker-footer")!.textContent).toBe(footer);
  await type(search(), "astra");
  expect(labels()).toEqual(["400k*", "872k"]);
  expect(scopes()).toEqual(["this conversation", "all conversations"]);
  expect(sizeRow()!.querySelector("[role=radiogroup]")!.getAttribute("aria-description")).toBe(`${contextScope} Twice the price above 400k.`);
  expect(root.querySelector(".picker-footer")).toBeNull();
  expect(getSizes.mock.calls).toEqual([["default", false], ["default", true], ["default", false]]);
});

test("a click sets the size for the agent, leaves the picker open and the conversation's model alone", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation((_p, _provider, _model, size: string) => {
    getSizes.mockImplementation(() => sizes(astra({ current: size === "maximum" ? 872_000 : 400_000 })));
    return getSizes();
  });
  await mount(onAstra);
  await open("model");
  await act(() => segments()[1].click());
  await flush();
  expect(setSize.mock.calls).toEqual([["default", "openai-codex", "gpt-6-astra", "maximum"]]);
  expect(labels()).toEqual(["400k", "872k*"]);
  expect(rowLabel("gpt-6-astra")).toBe("872k");
  await act(() => segments()[1].click()); // already chosen
  await act(() => segments()[0].click());
  await flush();
  expect(setSize.mock.calls.map((c) => c[3])).toEqual(["maximum", "standard"]);
  expect(labels()).toEqual(["400k*", "872k"]);
  expect(setModel).not.toHaveBeenCalled();
  expect(picker()).not.toBeNull();
});

test("the price line shows only while the chosen size reaches the higher price; a press shows the factors", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation(() => {
    getSizes.mockImplementation(() => sizes(astra({ current: 872_000 })));
    return getSizes();
  });
  await mount(onAstra);
  await open("model");
  expect(price()).toBeNull();
  await act(() => segments()[1].click());
  await flush();
  expect(price()!.textContent).toBe("API costs more above 400k.");
  expect(sizeRow()!.textContent).not.toContain("Twice");
  await act(() => price()!.click());
  expect(price()!.getAttribute("aria-expanded")).toBe("true");
  expect(sizeRow()!.querySelector(".picker-price p")!.textContent).toBe("Twice the price above 400k.");
  // Tab reaches it after the sizes.
  segments()[1].focus();
  await key(document.activeElement!, "Tab");
  expect(document.activeElement).toBe(price());
  await key(price()!, "Tab");
  expect(document.activeElement).toBe(search());
});

test("a standard size above the price step shows the price line at once", async () => {
  getSizes.mockImplementation(() => sizes(astra({ price_above: 272_000 })));
  await mount(onAstra);
  await open("model");
  expect(labels()).toEqual(["400k*", "872k"]);
  expect(price()!.textContent).toBe("API costs more above 272k.");
});

test("before a conversation exists the effort is for the new one", async () => {
  await act(() => {
    render(<Picker store={profileStore("default")} conversationID="" current={onAstra} profileDefault={profileDefault} onChoose={() => {}} onClose={() => {}} />, root);
  });
  await flush();
  expect(scopes()).toEqual(["new conversation"]);
});

test("on the start screen the picker gets the room below the composer, also after a resize", async () => {
  const rect = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect");
  rect.mockReturnValue({ bottom: window.innerHeight - 400 } as DOMRect);
  await act(() => {
    render(<Picker store={profileStore("default")} conversationID="" current={onAstra} profileDefault={profileDefault} onChoose={() => {}} onClose={() => {}} />, root);
  });
  const room = () => picker()!.style.getPropertyValue("--picker-room");
  expect(room()).toBe("400px");
  rect.mockReturnValue({ bottom: window.innerHeight - 250 } as DOMRect);
  window.dispatchEvent(new Event("resize"));
  expect(room()).toBe("250px");
  rect.mockRestore();
});

test("the Context row by keyboard: Tab reaches it, arrows move the focus without a change", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  await mount(onAstra);
  await open("model");
  await key(search(), "Tab");
  await key(document.activeElement!, "Tab");
  expect(document.activeElement!.textContent).toBe("400k");
  await key(document.activeElement!, "ArrowRight");
  expect(document.activeElement!.textContent).toBe("872k");
  await key(document.activeElement!, "Tab"); // from a segment that is not chosen, too
  expect(document.activeElement).toBe(search());
  expect(setSize).not.toHaveBeenCalled();
});

test("a hand-made size is shown as it is; without a known maximum it has no row", async () => {
  getSizes.mockImplementation(() => sizes(astra({ current: 600_000 }), { provider: "fake", model: "think", current: 20_000, standard: 32_000 }));
  await mount(onAstra);
  await open("model");
  expect(labels()).toEqual(["400k", "600k*", "872k"]);
  expect(rowLabel("think")).toBe("20k");
  await type(search(), "think");
  expect(sizeRow()).toBeNull();
});

test("a refused size keeps the old one and says why, also in a picker opened again; seen, it is gone", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  let refuse: (e: unknown) => void = () => {};
  setSize.mockImplementation(() => new Promise((_, reject) => (refuse = reject)));
  await mount(onAstra);
  await open("model");
  await act(() => segments()[1].click());
  expect(sizeRow()!.querySelector("[role=status]")!.textContent).toBe("Changing to 872k…");
  await act(() => segments()[1].click()); // one change of a model at a time
  expect(setSize).toHaveBeenCalledTimes(1);
  await key(search(), "Escape");
  await open("model");
  expect(sizeRow()!.querySelector("[role=status]")).not.toBeNull();
  await key(search(), "Escape");
  await act(() => refuse(JSON.stringify({ code: "internal", message: "disk full", retryable: false })));
  await flush();
  await open("model");
  expect(alert()).toBe("Context size not changed: disk full");
  expect(labels()).toEqual(["400k*", "872k"]);
  await key(search(), "Escape");
  await open("model");
  expect(alert()).toBeUndefined();
});

const lost = () => Promise.reject(JSON.stringify({ code: "unavailable", message: "connection lost", retryable: true }));

test("a lost answer: the sizes are read again and decide", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation(() => {
    getSizes.mockImplementation(() => sizes(astra({ current: 872_000 })));
    return lost();
  });
  await mount(onAstra);
  await open("model");
  await act(() => segments()[1].click());
  await flush();
  expect(alert()).toBeUndefined();
  expect(labels()).toEqual(["400k", "872k*"]);
});

test("while the result of a change is unknown no size is shown as chosen, also after reopening; the next read settles it", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation(() => {
    getSizes.mockImplementation(lost);
    return lost();
  });
  await mount(onAstra);
  await open("model");
  await act(() => segments()[1].click());
  await flush();
  for (let i = 0; i < 2; i++) {
    expect(alert()).toBe("It is not known whether the context size changed: connection lost");
    expect(sizeRow()).toBeNull();
    expect(root.querySelector(".picker-context")).toBeNull();
    await key(search(), "Escape");
    await open("model");
  }
  await key(search(), "Escape");
  getSizes.mockImplementation(() => sizes(astra({ current: 872_000 })));
  await open("model");
  expect(alert()).toBeUndefined();
  expect(labels()).toEqual(["400k", "872k*"]);
});

test("a failure stays readable when the model has no choice any more", async () => {
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation(() => {
    getSizes.mockImplementation(() => sizes(astra({ maximum: undefined })));
    return Promise.reject(JSON.stringify({ code: "invalid_request", message: "no larger size is known", retryable: false }));
  });
  await mount(onAstra);
  await open("model");
  await act(() => segments()[1].click());
  await flush();
  expect(sizeRow()).toBeNull();
  expect(alert()).toBe("Context size not changed: no larger size is known");
});

test("answers never go back in time: a slow refresh is not shown itself, and reads wait for a change", async () => {
  let current = 400_000;
  const refreshes: (() => void)[] = [];
  getSizes.mockImplementation((_p, refresh: boolean) => {
    const seen = sizes(astra({ current }));
    return refresh ? new Promise((resolve) => refreshes.push(() => resolve(seen))) : seen;
  });
  await mount(onAstra);
  await open("model");
  await key(search(), "Escape");
  current = 872_000; // by another window
  await open("model");
  expect(labels()).toEqual(["400k", "872k*"]);
  await act(() => refreshes.splice(0).forEach((answer) => answer())); // they hold 400k
  await flush();
  expect(labels()).toEqual(["400k", "872k*"]);

  // The answer to a change is older than what is read after it.
  let commit: () => void = () => {};
  setSize.mockImplementation(() => new Promise((resolve) => (commit = () => resolve(sizes(astra({ current: 400_000 }))))));
  await act(() => segments()[0].click());
  await key(search(), "Escape");
  await open("model");
  current = 600_000;
  await act(() => commit());
  await flush();
  expect(labels()).toEqual(["400k", "600k*", "872k"]);
});

test("a read that never answers holds up neither a change nor later reads", async () => {
  getSizes.mockImplementationOnce(() => new Promise(() => {}));
  getSizes.mockImplementation(() => sizes(astra()));
  setSize.mockImplementation(() => {
    getSizes.mockImplementation(() => sizes(astra({ current: 872_000 })));
    return sizes(astra({ current: 872_000 }));
  });
  await mount(onAstra);
  await open("model"); // its read hangs
  await key(search(), "Escape");
  await open("model");
  expect(labels()).toEqual(["400k*", "872k"]);
  await act(() => segments()[1].click());
  await flush();
  expect(labels()).toEqual(["400k", "872k*"]);
  expect(sizeRow()!.querySelector("[role=status]")).toBeNull();
});

test("a change without an answer in time is unknown, is settled by the next read, and can be made again", async () => {
  const store = profileStore("default");
  getSizes.mockImplementation(() => sizes(astra()));
  await loadContextSizes(store);
  vi.useFakeTimers();
  try {
    setSize.mockImplementation(() => new Promise(() => {}));
    getSizes.mockImplementation(() => new Promise(() => {}));
    void chooseContextSize(store, "openai-codex", "gpt-6-astra", "maximum");
    const status = () => contextSizes(store).changes.value["openai-codex/gpt-6-astra"]?.status;
    expect(status()).toBe("sending");
    await vi.advanceTimersByTimeAsync(answerMs);
    expect(status()).toBe("unknown");
    expect(contextSizes(store).models.value).toBeNull();
    await vi.advanceTimersByTimeAsync(answerMs);
    getSizes.mockImplementation(() => sizes(astra()));
    await loadContextSizes(store);
    expect(status()).toBe("failed");
    void chooseContextSize(store, "openai-codex", "gpt-6-astra", "maximum");
    expect(setSize).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
  }
});

test("when the read after a change fails, the change's own answer never replaces newer sizes", async () => {
  const store = profileStore("default");
  const current = () => contextSizes(store).models.value?.[0].current;
  const change = () => chooseContextSize(store, "openai-codex", "gpt-6-astra", "maximum");
  getSizes.mockImplementation(() => sizes(astra()));
  await loadContextSizes(store);

  // Read after the change, while its own read is on the way: kept.
  let fail: () => void = () => {};
  setSize.mockImplementation(() => sizes(astra({ current: 872_000 })));
  getSizes.mockImplementationOnce(() => new Promise((_, reject) => (fail = () => reject(JSON.stringify({ code: "unavailable", message: "gone", retryable: true })))));
  const first = change();
  await flush();
  await loadContextSizes(store); // another client chose the standard size again
  fail();
  await first;
  expect(current()).toBe(400_000);

  // Read before the change ended: neither it nor the answer is known to hold.
  let commit: () => void = () => {};
  setSize.mockImplementation(() => new Promise((resolve) => (commit = () => resolve(sizes(astra({ current: 872_000 }))))));
  const second = change();
  getSizes.mockImplementation(() => sizes(astra({ current: 600_000, maximum: 600_000 })));
  await loadContextSizes(store);
  expect(current()).toBe(600_000);
  getSizes.mockImplementationOnce(lost);
  commit();
  await second;
  expect(contextSizes(store).models.value).toBeNull();
  expect(contextSizes(store).changes.value).toEqual({});
  await loadContextSizes(store);
  expect(current()).toBe(600_000);
});

test("after a switch to another home nothing more is sent for the old one", async () => {
  const store = profileStore("default");
  let answer: () => void = () => {};
  getSizes.mockImplementation(() => new Promise((resolve) => (answer = () => resolve(sizes(astra())))));
  const loading = loadContextSizes(store);
  adopt(2);
  answer();
  await loading;
  await chooseContextSize(store, "openai-codex", "gpt-6-astra", "maximum");
  expect(getSizes).toHaveBeenCalledTimes(1);
  expect(setSize).not.toHaveBeenCalled();

  // The answer to a change sent before the switch starts no read in the new home.
  let changed: () => void = () => {};
  setSize.mockImplementation(() => new Promise((resolve) => (changed = () => resolve(sizes(astra())))));
  const changing = chooseContextSize(profileStore("default"), "openai-codex", "gpt-6-astra", "maximum");
  expect(setSize).toHaveBeenCalledTimes(1);
  adopt(3);
  changed();
  await changing;
  expect(getSizes).toHaveBeenCalledTimes(1);
  generation.value = 1;
});

test("known sizes show before the provider answers; without this agent's sizes no size is shown", async () => {
  getSizes.mockImplementation((_p, refresh: boolean) => (refresh ? new Promise(() => {}) : sizes(astra({ current: 600_000 }))));
  await mount(onAstra);
  await open("model");
  expect(labels()).toEqual(["400k", "600k*", "872k"]);
  await key(search(), "Escape");

  resetPicker();
  getSizes.mockImplementation(() => Promise.reject(JSON.stringify({ code: "not_found", message: "unknown route", retryable: false })));
  await open("model");
  expect(sizeRow()).toBeNull();
  expect(alert()).toBeUndefined();
  expect(names()).toHaveLength(models.length);
  expect(root.querySelector(".picker-context")).toBeNull();
});
