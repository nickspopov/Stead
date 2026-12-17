// The Context and Conversation details panels: plain-language budget facts
// derived from the context route and the documented thresholds, what the
// model sees, the measurement basis, and the actions in place.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { ContextBudget } from "../src/bridge/capabilities";
import type { Conversation, Info } from "../src/bridge/types";
import { SidePanel } from "../src/panel";
import { basisOf, budgetFacts, headline, summaryOf } from "../src/panel/context-facts";
import { openPanel, panelStack } from "../src/panel/state";
import { info } from "../src/shell/data";
import { phone, section, windowWidth } from "../src/shell/state";
import { reading, readingKey } from "../src/transcript/reading";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import { workData } from "../src/work/state";
import { ContextGauge } from "../src/composer/gauge";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));

const id = "c0ffee00000000000000000000000001";
const conv: Conversation = {
  id,
  title: "stead-dev",
  origin: "local",
  writable: true,
  cwd: "/home/owner/projects/stead",
  model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" },
  active: true,
  last_run: { id: "run-1", status: "running", started_at: new Date(Date.now() - 65_000).toISOString() },
};

const budget = (over: Partial<ContextBudget> = {}): ContextBudget => ({
  context_tokens: 200_000,
  reserved_output_tokens: 32_000,
  safety_tokens: 8_000,
  input_limit: 160_000,
  estimated_input_tokens: 122_000,
  estimate_basis: "usage",
  image_tokens_per_image: 1600,
  image_bytes: 0,
  image_bytes_limit: 10 << 20,
  ...over,
});

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
const reply = (data: unknown) => Promise.resolve({ generation: 1, profile_id: "default", data: structuredClone(data) });

beforeEach(() => {
  app = {
    Context: vi.fn<Handler>(() => reply(fixture("context"))),
    Runtime: vi.fn<Handler>(() => reply(fixture("runtime"))),
    Skills: vi.fn<Handler>(() => reply(fixture("skills"))),
    Timings: vi.fn<Handler>(() => reply(fixture("timings"))),
    RunEvents: vi.fn<Handler>(() => reply(fixture("run_events"))),
    Work: vi.fn<Handler>(() => reply(fixture("work"))),
    Shells: vi.fn<Handler>(() => reply(fixture("shells"))),
    ShellTail: vi.fn<Handler>(() => reply(fixture("shell_tail"))),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  const store = profileStore("default");
  store.conversations.value = [conv];
  store.selected.value = id;
  workData(store).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: true, error: "", fetchedAt: 0 };
  panelStack.value = [];
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  panelStack.value = [];
  vi.restoreAllMocks();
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

async function show(...targets: Parameters<typeof openPanel>[0][]) {
  await act(() => {
    targets.forEach((t, i) => openPanel(t, i > 0));
    render(<SidePanel overlay={false} />, root);
  });
  await flush();
}

const text = () => root.textContent ?? "";
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
const click = async (el: Element | undefined) => {
  expect(el).toBeTruthy();
  await act(() => (el as HTMLElement).click());
  await flush();
};

test("only reported figures: no thresholds, no room before a summary, the unit follows the basis", () => {
  const f = budgetFacts(budget(), false);
  expect(f).toEqual({ window: 200_000, limit: 160_000, reserve: 32_000, safety: 8_000, used: 122_000, unit: "tokens", share: 122_000 / 160_000, managed: false, state: "ok" });
  expect(headline(f, false)).toBe("38k tokens below the input limit.");
  // Unreported policy is not derived, and unknown fields are not read.
  expect(budgetFacts({ ...budget(), compact_at: 1, warn_at: 1 } as ContextBudget, false)).toEqual(f);
  // A provider-managed context is measured against the window, with no limit claims.
  const managed = budgetFacts(budget({ unbounded: true }), false);
  expect([managed.managed, managed.state, managed.share]).toEqual([true, "managed", 122_000 / 200_000]);
  expect(headline(managed, false)).toBe("The provider keeps and compacts this context itself; Stead does not summarize it.");
  expect(headline(budgetFacts(budget({ unbounded: true, estimated_input_tokens: 190_000 }), false), false)).not.toMatch(/limit/);
  const over = budgetFacts(budget({ estimated_input_tokens: 161_000 }), false);
  expect([over.state, headline(over, false)]).toEqual(["over", "Above the 160k input limit."]);
  // An ordinary byte basis counts bytes; the Resident's figure is already in tokens.
  expect(budgetFacts(budget({ estimate_basis: "bytes" }), false).unit).toBe("bytes");
  expect(budgetFacts(budget({ estimate_basis: "bytes" }), true).unit).toBe("tokens");
  expect(headline(budgetFacts(budget(), true), true)).toMatch(/Resident settings/);
});

test("basis and summary read as plain facts; an unknown basis is named, not guessed", () => {
  expect(basisOf(budget({ estimate_basis: "reported" }))).toMatchObject({ label: "Provider count", exact: true });
  expect(basisOf(budget({ estimate_basis: "calibrated" })).exact).toBe(false);
  expect(basisOf(budget({ estimate_basis: "bytes" })).detail).toBe("No provider usage yet: the figure counts bytes, an upper bound on tokens.");
  expect(basisOf(budget({ estimate_basis: "bytes" }), true).label).toBe("Text-size estimate");
  expect(basisOf(budget({ estimate_basis: "" as never })).detail).toBe("The daemon reported the basis “none”.");
  const m = fixture("context").current_manifest;
  expect(summaryOf(m)).toEqual({ kind: "summary", through: 1832 });
  expect(summaryOf({ ...m, fold_count: 2 })).toEqual({ kind: "folds", count: 2, newest: 1832 });
  expect(summaryOf({ ...m, summary_through: 0 })).toEqual({ kind: "none" });
});

test("context: the limit arithmetic, the active-run note, the byte basis and an over-limit headline; no policy claims", async () => {
  app.Context.mockImplementation(() => reply({ ...fixture("context"), budget: budget({ estimate_basis: "bytes", estimated_input_tokens: 500_000 }) }));
  await show({ kind: "context", conversationId: id });
  expect(root.querySelector(".pbig")?.textContent).toBe("500k bytes of 160k input · 313%");
  expect(text()).toContain("200k window − 32k reply − 8.0k safety = 160k input limit.");
  expect(text()).not.toMatch(/Summary at|warned|a third/);
  expect(text()).toContain("A run is active: the figure updates when it ends.");
  expect(text()).toContain("Byte count");
  expect(text()).toContain("root files in full; files in folders are listed for the model to read on demand.");
  expect(root.querySelector(".cx-head.over")?.textContent).toBe("Above the 160k input limit.");
});

test("context: the Resident has no Compact now and no thresholds, and links to its settings", async () => {
  profileStore("default").conversations.value = [{ ...conv, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }];
  await show({ kind: "context", conversationId: id });
  expect(button("Compact now")).toBeUndefined();
  expect(Array.from(root.querySelectorAll(".pact")).map((b) => b.textContent)).toContain("Resident settingsfold budget");
  expect(text()).toContain("These figures describe the Resident's last accepted step, not a new projection.");
});

test("context: a Resident byte basis is labelled as a token estimate, without a byte unit", async () => {
  profileStore("default").conversations.value = [{ ...conv, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }];
  app.Context.mockImplementation(() => reply({ ...fixture("context"), budget: budget({ estimate_basis: "bytes" }) }));
  await show({ kind: "context", conversationId: id });
  expect(root.querySelector(".pbig")?.textContent).toBe("122k of 160k input · 76%");
  expect(text()).toContain("Text-size estimate");
  await click(button("Diagnostics"));
  expect(text()).toContain("122,000 tokens");
  expect(text()).not.toMatch(/a third|Threshold/);
});

test("context: Show reveals the marker through the conversation's Reading, and only while it is on screen", async () => {
  const marker = document.createElement("div");
  marker.className = "compaction-marker";
  marker.dataset.through = "1832";
  document.body.appendChild(marker);
  const page = reading(readingKey("default", id));
  const revealed = vi.spyOn(page, "reveal").mockImplementation(() => {});
  section.value = "conversations";
  await show({ kind: "context", conversationId: id });
  await click(button("Show"));
  expect(revealed).toHaveBeenCalledWith(marker);
  // Another conversation selected: no Show, and the panel's own action does nothing.
  revealed.mockClear();
  profileStore("default").selected.value = "other";
  await show({ kind: "context", conversationId: id });
  expect(button("Show")).toBeUndefined();
  marker.remove();
});

test("context: on a phone Show closes the panel sheet that covers the transcript", async () => {
  const marker = document.createElement("div");
  marker.className = "compaction-marker";
  marker.dataset.through = "1832";
  document.body.appendChild(marker);
  vi.spyOn(reading(readingKey("default", id)), "reveal").mockImplementation(() => {});
  section.value = "conversations";
  windowWidth.value = 500;
  expect(phone.value).toBe(true);
  await show({ kind: "context", conversationId: id });
  await click(button("Show"));
  expect(panelStack.value).toEqual([]);
  windowWidth.value = 1440;
  marker.remove();
});

test("context: diagnostics stay folded until asked; Copy as JSON copies the route state as reported", async () => {
  const writeText = vi.fn(() => Promise.resolve());
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  await show({ kind: "context", conversationId: id });
  expect(button("Copy as JSON")).toBeUndefined();
  await click(button("Diagnostics"));
  expect(button("Diagnostics")!.getAttribute("aria-expanded")).toBe("true");
  expect(text()).toContain("a1b2c3d4e5f60718293a4b5c6d7e8f9012345678");
  await click(button("Copy as JSON"));
  const copied = JSON.parse((writeText.mock.calls[0] as unknown as [string])[0]);
  expect(copied).toEqual(fixture("context"));
});

test("details: the run, running subagents and shells open on the back stack; queued input is counted", async () => {
  const store = profileStore("default");
  workData(store).value = {
    ...workData(store).value,
    trees: [{ root_id: id, agents: [
      { id: "kid-1", parent_id: id, depth: 1, name: "researcher", status: "running", model: "m", activity: "Reading sources", tool_count: 3, elapsed_seconds: 30 },
      { id: "kid-2", parent_id: id, depth: 1, name: "done", status: "completed", model: "m", tool_count: 3, elapsed_seconds: 30 },
    ] }],
    shells: [{ id: "sh-1", conversation_id: id, command: "go test ./...", pid: 1, status: "running", running: true, exit_code: null, persistent: false, cwd: "/tmp", generation: 1, created_at: new Date().toISOString() }],
    queues: { [id]: [{ work_id: "w1", mode: "steer", preview: { text: "a", bytes: 1, truncated: false }, created_at: "" }, { work_id: "w2", mode: "follow_up", preview: { text: "b", bytes: 1, truncated: false }, created_at: "" }, { work_id: "w3", mode: "follow_up", preview: { text: "c", bytes: 1, truncated: false }, created_at: "" }] },
  };
  await show({ kind: "details", conversationId: id });
  expect(root.querySelector(".pill.run")?.textContent).toMatch(/^Working · 1m 0[5-9]s$/);
  expect(text()).toContain("1 steer is waiting to join the current run.");
  expect(text()).toContain("2 messages are queued for the next run.");
  expect(text()).not.toContain("Nothing is running.");
  expect(Array.from(root.querySelectorAll(".pact-l")).map((e) => e.textContent)).toEqual(["Current run", "researcher", "go test ./...", "Context"]);
  await click(Array.from(root.querySelectorAll(".pact")).find((b) => b.textContent?.includes("researcher")));
  expect(panelStack.value.map((t) => t.kind)).toEqual(["details", "subagent"]);
  await click(button("Back"));
  await click(Array.from(root.querySelectorAll(".pact")).find((b) => b.textContent?.includes("Current run")));
  expect(panelStack.value.at(-1)).toEqual({ kind: "run", conversationId: id, runId: "run-1" });
});

test("details: a skill warning is reported; the context row opens the Context panel", async () => {
  profileStore("default").conversations.value = [{ ...conv, active: false, last_run: { id: "run-1", status: "failed" } }];
  await show({ kind: "details", conversationId: id });
  expect(root.querySelector(".pill.err")?.textContent).toBe("Last run failed");
  expect(text()).toContain("Nothing is running.");
  expect(text()).toContain("1 skill file was not loaded; see Skills.");
  await click(Array.from(root.querySelectorAll(".pact")).find((b) => b.textContent?.includes("122k of 160k · 76%")));
  expect(panelStack.value.map((t) => t.kind)).toEqual(["details", "context"]);
});

test("details: a subagent's own running children are found in its root's tree", async () => {
  const child: Conversation = { ...conv, id: "kid-1", origin: "child", writable: false, parent_id: id, title: "researcher", last_run: undefined };
  const store = profileStore("default");
  store.childPath.value = [child];
  workData(store).value = {
    ...workData(store).value,
    trees: [{ root_id: id, agents: [
      { id: "kid-1", parent_id: id, depth: 1, name: "researcher", status: "running", model: "m", tool_count: 3, elapsed_seconds: 30 },
      { id: "grand-1", parent_id: "kid-1", depth: 2, name: "fetcher", status: "running", model: "m", activity: "Fetching", tool_count: 1, elapsed_seconds: 5 },
    ] }],
  };
  await show({ kind: "details", conversationId: "kid-1" });
  expect(Array.from(root.querySelectorAll(".pact-l")).map((e) => e.textContent)).toContain("fetcher");
  expect(text()).toContain("Subagent of stead-dev");
  store.childPath.value = [];
});

test("details: work that is not loaded or failed is not reported as idle", async () => {
  const store = profileStore("default");
  profileStore("default").conversations.value = [{ ...conv, active: false }];
  workData(store).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: false, error: "", fetchedAt: null };
  await show({ kind: "details", conversationId: id });
  expect(text()).toContain("Loading subagents and shells…");
  expect(text()).not.toContain("Nothing is running.");
  await act(() => {
    workData(store).value = { ...workData(store).value, error: "daemon unreachable" };
  });
  expect(text()).toContain("Subagents and shells unavailable: daemon unreachable");
  expect(text()).not.toContain("Nothing is running.");
});

test("details: the model rows say what a new run would use, apart from the active run", async () => {
  await show({ kind: "details", conversationId: id });
  expect(Array.from(root.querySelectorAll("dt")).map((d) => d.textContent)).toContain("New run");
  expect(text()).toContain("“New run” is what a run started now would use, not necessarily the model of the active run.");
  expect(text()).toContain("A run started now loads");
});

test("context: a provider-managed context shows its window, no input limit, reserve or Compact now", async () => {
  app.Context.mockImplementation(() => reply({ ...fixture("context"), budget: { ...fixture("context").budget, unbounded: true } }));
  await show({ kind: "context", conversationId: id });
  expect(root.querySelector(".pbig")?.textContent).toBe("122k of 200k window · 61%");
  expect(root.querySelector(".cx-head")?.textContent).toBe("The provider keeps and compacts this context itself; Stead does not summarize it.");
  expect(text()).not.toMatch(/input limit|Reply reserve|Safety margin|Free input/);
  expect(button("Compact now")).toBeUndefined();
  expect(text()).toContain("Provider-managed context: the provider keeps and compacts it");
  await click(button("Diagnostics"));
  expect(text()).toContain("Provider (unbounded)");
});

test("details: a provider-managed context row reads against the window", async () => {
  app.Context.mockImplementation(() => reply({ ...fixture("context"), budget: { ...fixture("context").budget, unbounded: true } }));
  await show({ kind: "details", conversationId: id });
  expect(text()).toContain("122k of 200k window · 61%");
});

test("composer gauge: a provider-managed context is measured against the window and says who manages it", async () => {
  const ordinary = fixture("context");
  app.Context.mockImplementation(() => reply({ ...ordinary, budget: { ...ordinary.budget, unbounded: true } }));
  await act(() => render(<ContextGauge store={profileStore("default")} conversation={conv} />, root));
  await flush();
  expect(root.querySelector(".context-gauge")?.getAttribute("aria-label")).toBe("Context 61%");
  await click(root.querySelector(".context-gauge")!);
  const pop = document.querySelector(".context-pop")!;
  expect(pop.querySelector(".context-big")?.textContent).toBe("122k of 200k window · 61%");
  expect(pop.textContent).toContain("The provider keeps and compacts this context itself; Stead does not compact it.");
  expect(pop.textContent).not.toContain("input");
  render(null, root);
  // An ordinary context keeps the input-limit reading.
  app.Context.mockImplementation(() => reply(ordinary));
  await act(() => render(<ContextGauge store={profileStore("default")} conversation={{ ...conv, id: "c0ffee00000000000000000000000002" }} />, root));
  await flush();
  expect(root.querySelector(".context-gauge")?.getAttribute("aria-label")).toBe("Context 76%");
});
