// W6 (spec §3.2, §10 W6): the side panel renders each object kind from the
// local API fixtures, keeps a back stack, and Esc returns focus to the trigger.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info } from "../src/bridge/types";
import { SidePanel } from "../src/panel";
import { backPanel, closePanel, lastPanel, openPanel, panelStack } from "../src/panel/state";
import { segments } from "../src/panel/subagent";
import { info } from "../src/shell/data";
import { activeProfileId, connection, home, profileStore } from "../src/state/profile";
import { togglePanel } from "../src/shell/keys";
import { configureTranscriptAPI, transcript } from "../src/state/transcript";
import type { RowItem } from "../src/transcript/completeness";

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
};

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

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
    CancelAgent: vi.fn<Handler>((_p, rid) => reply({ request_id: rid, command_id: "x", type: "agent.cancel", status: "settled" })),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  profileStore("default").conversations.value = [conv];
  panelStack.value = [];
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  panelStack.value = [];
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

const title = () => root.querySelector(".ptitle")?.textContent;
const text = () => root.textContent ?? "";
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label)!;

test("closed panel renders nothing", async () => {
  await act(() => render(<SidePanel overlay={false} />, root));
  expect(root.querySelector(".panel")).toBeNull();
});

test("subagent: status, model, steps, task, Open conversation and Stop for a running child", async () => {
  await show({ kind: "subagent", conversationId: id, childId: "c4110000000000000000000000000003" });
  expect(app.Work).toHaveBeenCalledWith("default", id);
  expect(title()).toBe("researcher");
  expect(root.querySelector(".pill.run")?.textContent).toMatch(/^Running /);
  expect(text()).toContain("Subagent of stead-dev");
  expect(button("Open conversation")).toBeTruthy();
  button("Stop subagent").click();
  await flush();
  expect(app.CancelAgent.mock.calls[0].slice(2)).toEqual([id, "c4110000000000000000000000000003"]);
});

test("subagent: a finished child has no Stop", async () => {
  await show({ kind: "subagent", conversationId: id, childId: "c4110000000000000000000000000004" });
  expect(title()).toBe("summarizer");
  expect(root.querySelector(".pill.ok")?.textContent).toMatch(/^Completed · /);
  expect(button("Stop subagent")).toBeUndefined();
});

test("subagent: a waiting child has Stop and its last turn is not shown as the Report", async () => {
  const work = fixture("work");
  work.agents[1].status = "waiting";
  app.Work.mockImplementation(() => reply(work));
  await show({ kind: "subagent", conversationId: id, childId: "c4110000000000000000000000000004" });
  expect(root.querySelector(".pill.warn")?.textContent).toMatch(/^Waiting · 12\.0 s$/);
  expect(text()).toContain("Latest turn");
  expect(text()).not.toContain("Report");
  button("Stop subagent").click();
  await flush();
  expect(app.CancelAgent.mock.calls[0].slice(2)).toEqual([id, "c4110000000000000000000000000004"]);
});

test("subagent: a folded step group in the child transcript expands and collapses by click and by keyboard", async () => {
  const child = "c4110000000000000000000000000004";
  const t = transcript("default", child);
  const step = (n: number): RowItem => ({ kind: "row", key: `m:${n}`, order: n, row: { id: n, kind: "step", step: { call_id: `k${n}`, tool_name: "python_repl", status: "ok", duration_ms: 10, code: { text: `print(${n})`, bytes: 8, truncated: false } } } });
  t.items.value = [step(1), step(2), step(3)] as never;
  t.loaded.value = true;
  await show({ kind: "subagent", conversationId: id, childId: child });
  const toggle = root.querySelector<HTMLButtonElement>(".mini .run-toggle")!;
  expect([toggle.textContent, toggle.getAttribute("aria-expanded"), root.querySelectorAll(".mini [data-key]").length]).toEqual(["Worked·3 steps", "false", 0]);
  await act(() => toggle.click());
  expect([toggle.getAttribute("aria-expanded"), Array.from(root.querySelectorAll(".mini [data-key]")).map((r) => r.getAttribute("data-key"))]).toEqual(["true", ["m:1", "m:2", "m:3"]]);
  // A native button: Enter and Space activate it through click.
  expect(toggle.tagName).toBe("BUTTON");
  await act(() => toggle.click());
  expect([toggle.getAttribute("aria-expanded"), root.querySelectorAll(".mini [data-key]").length]).toEqual(["false", 0]);
  t.items.value = [];
  t.loaded.value = false;
});

test("shell: command title, exit state and its tail", async () => {
  await show({ kind: "shell", conversationId: id, shellId: "5be11000000000000000000000000051" });
  expect(title()).toBe("npm test");
  expect(root.querySelector(".pill")?.textContent).toBe("Exited 1");
  expect(app.ShellTail).toHaveBeenCalled();
});

test("run: duration split, tokens and the call list from timings and run events", async () => {
  await show({ kind: "run", conversationId: id, runId: "a11ce000000000000000000000000010" });
  expect(app.RunEvents).toHaveBeenCalledWith("default", id, "a11ce000000000000000000000000010");
  for (const key of ["Model", "Tools", "Idle", "Tokens", "Cache hit"]) {
    expect(Array.from(root.querySelectorAll("dt")).map((d) => d.textContent)).toContain(key);
  }
  expect(root.querySelectorAll(".pcalls .row").length).toBeGreaterThan(0);
});

test("run: a first-output timeout is explained without displaying upstream text", async () => {
  app.RunEvents.mockImplementationOnce(() => reply({ events: [
    { kind: "model", detail: "private error", status: "error" },
    { kind: "host", detail: "failure: model/first-output-timeout" },
  ] }));
  await show({ kind: "run", conversationId: id, runId: "timed-out" });
  expect(root.textContent).toContain("Timed out waiting for the first model output");
  expect(root.textContent).not.toContain("private error");
});

test("run: a failed model call counts as one, not as a failed tool", async () => {
  const runId = "a11ce000000000000000000000000010";
  const timings = (await app.Timings("default", id, 50)) as { data: { runs: { run_id: string; model_calls: number; tool_calls: number; failed_calls: number }[] } };
  app.Timings.mockImplementationOnce(() => reply({ runs: [{ ...timings.data.runs.find((r) => r.run_id === runId)!, model_calls: 1, tool_calls: 0, failed_calls: 2 }] }));
  app.RunEvents.mockImplementationOnce(() => reply({ events: [
    { kind: "model", detail: "anthropic/m error: private error", status: "error", started_ns: 0, finished_ns: 1 },
    { kind: "host", detail: "context-build", status: "error" },
    { kind: "host", detail: "failure: model/sign-in", status: "ok" },
  ] }));
  await show({ kind: "run", conversationId: id, runId });
  const facts = Array.from(root.querySelectorAll("dd")).map((d) => d.textContent);
  expect(facts[0]).toMatch(/1 call · 1 failed$/);
  expect(facts[1]).toMatch(/0 calls$/);
  expect(root.textContent).toContain("stead auth login --provider anthropic");
});

test("context: one big number, the window bar with its parts, the basis, and the compaction request", async () => {
  await show({ kind: "context", conversationId: id });
  expect(root.querySelector(".pbig")?.textContent).toMatch(/^\S+ of \S+ input · \d+%$/);
  expect(root.querySelector(".cx-bar[role=img]")?.getAttribute("aria-label")).toBe("122k tokens in context, 38k free, 32k reserved for the reply, 8.0k safety margin, of a 200k window");
  expect(root.querySelector(".cx-head")?.textContent).toBe("38k tokens below the input limit.");
  expect(text()).not.toMatch(/summarized\b|warned/);
  expect(root.querySelector(".badge")?.textContent).toBe("Estimate");
  expect(text()).toContain("The prompt size the provider last reported, plus an estimate of what was added since.");
  expect(button("Compact now")).toBeTruthy();
});

test("context: an accepted step refetches, including a tool batch, but not its tool calls or results", async () => {
  const listeners: ((e: Envelope) => void)[] = [];
  window.runtime = { EventsOn: (_name: string, fn: (e: Envelope) => void) => (listeners.push(fn), () => {}) };
  profileStore("default").conversations.value = [{ ...conv, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }];
  const reported = fixture("context");
  reported.budget.estimate_basis = "reported";
  const empty = fixture("context");
  empty.budget.input_limit = 0;
  empty.budget.estimate_basis = "";
  app.Context.mockImplementationOnce(() => reply(empty)).mockImplementation(() => reply(reported));
  await show({ kind: "context", conversationId: id });
  expect(root.querySelector("p.pnote")?.textContent).toBe("No accepted step yet.");
  const appended = (role: string, tool_call_id?: string) =>
    act(() => listeners.forEach((fn) => fn({ generation: profileStore("default").generation, profile_id: "default", event: { seq: 1, cursor: "x:1", conversation_id: id, kind: "message.appended", payload: { id: 1, role, tool_call_id } } })));
  const calls = app.Context.mock.calls.length;
  await appended("assistant");
  await appended("assistant", "call-1");
  await appended("assistant", "call-2");
  await appended("tool", "call-1");
  await appended("user");
  await flush();
  expect(app.Context.mock.calls.length).toBe(calls + 1);
  expect(root.querySelector(".badge")?.textContent).toBe("Exact");
  expect(text()).toContain("Input tokens the provider reported for the last accepted step.");
  expect(button("Compact now")).toBeUndefined();
});

test("details: where it works, the model, what the next run loads", async () => {
  await show({ kind: "details", conversationId: id });
  expect(title()).toBe("Conversation details");
  const keys = Array.from(root.querySelectorAll("dt")).map((d) => d.textContent);
  expect(keys).toEqual(["Directory", "Runs on", "Execution", "New run", "Instructions", "Project skills", "Agent skills"]);
  expect(text()).toContain("anthropic/claude-opus-5-5 · medium");
  expect(text()).toContain("Local conversation");
});

test("step: the committed step from the transcript store, or a note when it is not loaded", async () => {
  const t = transcript("default", id);
  t.items.value = [
    { kind: "row", key: "m:7", order: 7, row: { id: 7, kind: "step", step: { call_id: "k7", tool_name: "python_repl", status: "error", duration_ms: 1200, code: { text: 'await bash("""go vet ./...\n""")', bytes: 30, truncated: false } } } },
  ] as never;
  await show({ kind: "step", conversationId: id, messageId: 7 });
  expect(title()).toBe("bash · go vet ./...");
  expect(text()).toContain("Failed");
  expect(root.querySelector("[data-call=k7]")).not.toBeNull();
  await act(() => openPanel({ kind: "step", conversationId: id, messageId: 8 }));
  expect(text()).toContain("This step is not loaded");
  t.items.value = [];
});

test("back stack: Back shows the previous object; Esc closes and returns focus to the trigger", async () => {
  const trigger = document.createElement("button");
  document.body.appendChild(trigger);
  trigger.focus();
  await show({ kind: "details", conversationId: id }, { kind: "context", conversationId: id });
  expect(title()).toBe("Context");
  expect(document.activeElement?.closest(".panel")).not.toBeNull();
  await act(() => button("Back").click());
  await flush();
  expect(title()).toBe("Conversation details");
  expect(button("Back")).toBeUndefined();
  await act(() => {
    root.querySelector(".panel")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  expect(panelStack.value).toEqual([]);
  expect(root.querySelector(".panel")).toBeNull();
  expect(document.activeElement).toBe(trigger);
  trigger.remove();
});

test("opening focuses the panel without scrolling it into view during its enter animation", async () => {
  const focus = vi.spyOn(HTMLElement.prototype, "focus");
  await show({ kind: "details", conversationId: id });
  expect(focus).toHaveBeenCalledWith({ preventScroll: true });
  focus.mockRestore();
});

test("segments: agent messages with step groups between them; the last group of a running child is Working", () => {
  const row = (n: number, kind: "assistant" | "step" | "user", text = ""): RowItem => ({ kind: "row", key: `m:${n}`, order: n, row: { id: n, kind, text: text ? { text, bytes: text.length, truncated: false } : undefined } });
  const items = [row(1, "user", "task"), row(2, "assistant", "a"), row(3, "step"), row(4, "step"), row(5, "assistant", "b"), row(6, "step")];
  expect(segments(items, true).map((s) => (s.t === "msg" ? s.text : `${s.steps}${s.running ? "*" : ""}`))).toEqual(["a", "2", "b", "1*"]);
  expect(segments(items, false, 2).map((s) => s.t)).toEqual(["msg", "work"]);
});

test("⌘I reopens the last object whichever path closed the panel, per home, profile and conversation", () => {
  profileStore("default").selected.value = id;
  const shell = { kind: "shell" as const, conversationId: id, shellId: "s1" };
  openPanel({ kind: "run", conversationId: id, runId: "r1" });
  openPanel(shell, true);
  closePanel(); // Esc and Close use this path
  togglePanel();
  expect(panelStack.value).toEqual([shell]);
  openPanel({ kind: "run", conversationId: id, runId: "r1" });
  openPanel(shell, true);
  backPanel();
  closePanel();
  expect(lastPanel(id)).toEqual({ kind: "run", conversationId: id, runId: "r1" });
  home.value = { home: "/tmp/other", generation: 1, connection: "connected" };
  expect(lastPanel(id)).toBeUndefined();
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  activeProfileId.value = "work";
  expect(lastPanel(id)).toBeUndefined();
  activeProfileId.value = "default";
  expect(lastPanel(id)?.kind).toBe("run");
  panelStack.value = [];
});
