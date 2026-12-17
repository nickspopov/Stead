// The Agent sheet and the side panel's Details/Context/Run views and
// the Kernel checkpoint, fed by the local API fixtures (internal/localapi/fixtures).
// Done checks: requested vs effective vs next-run model, the stale badge after
// 10 min, a failed refresh keeps data, a requested compaction stays Compacting,
// the cache read share formula and "Not reported", and MCP tools fetched only on click.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { agentTab, AgentSection } from "../src/agent/agent";
import { requestedFor } from "../src/agent/compaction";
import { installAgent } from "../src/agent/index";
import { readShare } from "../src/agent/usage";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info } from "../src/bridge/types";
import { dispatch } from "../src/commands/dispatcher";
import { KernelCheckpoint } from "../src/inspector/kernel";
import { SidePanel } from "../src/panel";
import { openPanel, panelStack, type PanelTarget } from "../src/panel/state";
import { pendingSelection, resetPicker } from "../src/picker/state";
import { info } from "../src/shell/data";
import { connection, home, profileStore } from "../src/state/profile";
import { CompactionStatus } from "../src/transcript/markers";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8")); // npm test runs in desktop/frontend

const conv: Conversation = {
  id: "c0ffee00000000000000000000000001",
  title: "stead-dev",
  origin: "local",
  writable: true,
  cwd: "/home/owner/projects/stead",
  model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" },
  active: false,
};

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
const handlers: ((e: Envelope) => void)[] = [];
let root: HTMLElement;

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

beforeEach(() => {
  handlers.length = 0;
  app = {
    Context: vi.fn<Handler>(() => reply(fixture("context"))),
    Runtime: vi.fn<Handler>(() => reply(fixture("runtime"))),
    Skills: vi.fn<Handler>(() => reply(fixture("skills"))),
    Skill: vi.fn<Handler>(() => reply(fixture("skill_file"))),
    MCPConnections: vi.fn<Handler>(() => reply(fixture("mcp_connections"))),
    MCPTools: vi.fn<Handler>(() => reply(fixture("mcp_tools"))),
    Timings: vi.fn<Handler>(() => reply(fixture("timings"))),
    RunEvents: vi.fn<Handler>(() => reply(fixture("run_events"))),
    Kernel: vi.fn<Handler>(() => reply(fixture("kernel"))),
    Info: vi.fn<Handler>(() => reply(fixture("info"), "")),
    Models: vi.fn<Handler>(() => reply(fixture("models"), "")),
    RequestCompaction: vi.fn<Handler>((_p, rid, c) =>
      reply({ request_id: rid, command_id: "cmd-1", type: "context.compact", conversation_id: c, status: "settled" }),
    ),
  };
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(1);
  resetPicker();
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
  panelStack.value = [];
  root.remove();
  vi.useRealTimers();
});

// Several act rounds: each lets effects run and the replies they trigger settle.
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
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label)!;

async function click(el: Element) {
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

async function panel(target: PanelTarget) {
  await act(() => {
    openPanel(target);
    render(<SidePanel overlay={false} />, root);
  });
  await flush();
}

const fact = (key: string) => Array.from(root.querySelectorAll("dt")).find((d) => d.textContent === key)?.nextElementSibling?.textContent;
const emit = (kind: string) =>
  act(() => handlers.forEach((h) => h({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: conv.id, kind } } as Envelope)));
const runID = "a11ce000000000000000000000000010";

test("details, context, run and kernel render from fixtures", async () => {
  pendingSelection(store(), conv.id).value = { provider: "openai-codex", model: "gpt-6-astra", thinking: "medium" };
  await panel({ kind: "details", conversationId: conv.id });
  // Requested equals what a new run would use, so only "New run" is shown.
  expect(fact("New run")).toBe("anthropic/claude-opus-5-5 · medium");
  expect(fact("Requested")).toBeUndefined();
  expect(fact("Selected")).toBe("openai-codex/gpt-6-astra · medium");
  expect(text()).toContain("The new selection applies from the next run.");
  expect(fact("Instructions")).toContain("AGENTS.md");
  expect(fact("Project skills")).toBe("stead-dev-test");
  expect(fact("Agent skills")).toBe("exa-search");

  await panel({ kind: "context", conversationId: conv.id });
  expect(root.querySelector(".pbig")!.textContent).toBe("122k of 160k input · 76%");
  expect(text()).toContain("Messages up to 1832 are replaced by one rolling summary.");
  expect(text()).toContain("84 messages verbatim after the summary.");
  render(null, root);
  app.Context.mockImplementationOnce(() => reply({ ...fixture("context"), current_manifest: { ...fixture("context").current_manifest, fold_count: 3 } }));
  await panel({ kind: "context", conversationId: conv.id });
  expect(text()).toContain("3 folds summarize older history; the newest ends at message 1832.");
  expect(text()).toContain("84 messages verbatim, some may precede the newest fold.");

  await panel({ kind: "run", conversationId: conv.id, runId: runID });
  expect(app.RunEvents).toHaveBeenCalledWith("default", conv.id, runID);
  expect(fact("Models")).toBe("codex/gpt-5.5, anthropic/claude-opus-5-5");

  render(null, root);
  await mount(<KernelCheckpoint store={store()} conversation={conv} />);
  expect(text()).toContain("Saved Python checkpoint");
  expect(text()).toContain("Not saved: client, df");
});

test("Selected is absent without a pending selection", async () => {
  await panel({ kind: "details", conversationId: conv.id });
  expect(fact("New run")).toBeTruthy();
  expect(fact("Selected")).toBeUndefined();
});

test("stale badge appears after 10 minutes (fake clock)", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-11-26T14:00:00Z") });
  agentTab.value = "skills";
  await mount(<AgentSection store={store()} />);
  expect(root.querySelector(".fresh .badge.warn")).toBeNull();
  await act(() => {
    vi.advanceTimersByTime(9 * 60 * 1000);
  });
  expect(root.querySelector(".fresh .badge.warn")).toBeNull();
  await act(() => {
    vi.advanceTimersByTime(60 * 1000 + 30 * 1000);
  });
  expect(root.querySelector(".fresh .badge.warn")?.textContent).toBe("stale");
  await click(button("Refresh skills"));
  expect(root.querySelector(".fresh .badge.warn")).toBeNull();
});

test("a failed refresh keeps the last data and says it failed", async () => {
  await panel({ kind: "context", conversationId: conv.id });
  expect(root.querySelector(".pbig")!.textContent).toContain("122k of 160k");
  app.Context.mockImplementation(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon unreachable", retryable: true })));
  await emit("run.finished");
  await flush();
  expect(app.Context).toHaveBeenCalledTimes(2);
  expect(root.querySelector(".pbig")!.textContent).toContain("122k of 160k");
  expect(text()).toContain("Refresh failed: daemon unreachable");
});

test("/compact requests compaction directly; the panel shows Compacting until a newer completed_at", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-11-26T14:00:00Z"), toFake: ["Date"] });
  const unregister = installAgent();
  try {
    await panel({ kind: "context", conversationId: conv.id });
    expect(root.querySelector(".compaction-attempt")?.textContent).toMatch(/^Last summary completed at (\d\d:\d\d|[A-Z][a-z]{2} \d+, \d{4}), through message 1832, after 2 attempts$/);
    const before = panelStack.value.length;

    // /compact sends the request at once with the focus; no form, no second click.
    const capabilities = info.value!.capabilities;
    await act(() => {
      expect(dispatch("compact", "keep the API-6 decisions", { profileId: "default", conversationId: conv.id }, capabilities)).toBe(true);
    });
    await flush();
    expect(app.RequestCompaction).toHaveBeenCalledTimes(1);
    expect(app.RequestCompaction).toHaveBeenCalledWith("default", expect.stringMatching(/^desktop-/), conv.id, "keep the API-6 decisions");
    expect(root.querySelector("textarea")).toBeNull();
    expect(panelStack.value.length).toBe(before);
    expect(root.querySelector(".compaction-pending")?.textContent).toBe("Compacting…");

    // The daemon still reports the older completed attempt: still Compacting.
    await emit("run.finished");
    await flush();
    expect(root.querySelector(".compaction-pending")).not.toBeNull();
    expect(root.querySelector(".compaction-attempt")).toBeNull();
    // pending:true from the daemon: Compacting.
    app.Context.mockImplementation(() => reply({ ...fixture("context"), pending: true, status: "pending" }));
    await emit("run.finished");
    await flush();
    expect(root.querySelector(".compaction-pending")).not.toBeNull();

    // A completed_at newer than the request resolves it.
    const done = fixture("context");
    done.finished_at = done.last_attempt.completed_at = done.last_attempt.finished_at = "2026-11-26T14:05:00Z";
    app.Context.mockImplementation(() => reply(done));
    await emit("run.finished");
    await flush();
    expect(root.querySelector(".compaction-pending")).toBeNull();
    expect(root.querySelector(".compaction-attempt")?.textContent).toContain("completed");
  } finally {
    unregister();
  }
});

test("Compact now in the panel requests compaction in one click", async () => {
  requestedFor(store(), conv.id).value = null;
  await panel({ kind: "context", conversationId: conv.id });
  await click(button("Compact now"));
  expect(app.RequestCompaction).toHaveBeenCalledWith("default", expect.stringMatching(/^desktop-/), conv.id, "");
  expect(root.querySelector(".compaction-pending")?.textContent).toBe("Compacting…");
  expect(button("Compact now").disabled).toBe(true);
});

test("a retry that fails exactly like the previous attempt is shown as failed, keyed on finished_at", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-11-26T14:00:00Z"), toFake: ["Date"] });
  requestedFor(store(), conv.id).value = null;
  const failure = (at: string) => ({ ...fixture("context"), status: "failed", finished_at: at, last_attempt: { status: "failed", kind: "oversized", attempts: 2, through: 9, error: "summary oversized", finished_at: at } });
  app.Context.mockImplementation(() => reply(failure("2026-11-26T13:00:00Z")));
  await panel({ kind: "context", conversationId: conv.id });
  await click(button("Compact now"));
  // The previous, identical failure does not answer the new request.
  expect(root.querySelector(".compaction-pending")?.textContent).toBe("Compacting…");
  app.Context.mockImplementation(() => reply(failure("2026-11-26T14:00:01Z")));
  await emit("run.finished");
  await flush();
  expect(root.querySelector(".compaction-pending")).toBeNull();
  expect(root.querySelector(".compaction-attempt")?.textContent).toContain("failed");
});

test("a same-ID retry of a request that already finished shows the result (original request time)", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-11-26T14:00:00Z"), toFake: ["Date"] });
  requestedFor(store(), conv.id).value = null;
  await panel({ kind: "context", conversationId: conv.id });
  // The first response is lost; a retryable error keeps the request id.
  app.RequestCompaction.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "connection lost", retryable: true })));
  await click(button("Compact now"));
  expect(text()).toContain("connection lost");
  // Meanwhile the daemon applied it; the retry later gets a duplicate receipt.
  const done = fixture("context");
  done.finished_at = done.last_attempt.completed_at = done.last_attempt.finished_at = "2026-11-26T14:00:01Z";
  app.Context.mockImplementation(() => reply(done));
  vi.setSystemTime(Date.parse("2026-11-26T14:00:30Z"));
  app.RequestCompaction.mockImplementationOnce((_p, rid, c) => reply({ request_id: rid, command_id: "cmd-1", type: "context.compact", conversation_id: c, status: "settled", duplicate: true }));
  await click(button("Compact now"));
  await emit("run.finished");
  await flush();
  const [first, second] = app.RequestCompaction.mock.calls;
  expect(second[1]).toBe(first[1]);
  expect(root.querySelector(".compaction-pending")).toBeNull();
  expect(root.querySelector(".compaction-attempt")?.textContent).toContain("completed");
});

test("a request that failed before any attempt is shown as failed", async () => {
  vi.useFakeTimers({ now: Date.parse("2026-11-26T14:00:00Z"), toFake: ["Date"] });
  requestedFor(store(), conv.id).value = null;
  await panel({ kind: "context", conversationId: conv.id });
  await click(button("Compact now"));
  app.Context.mockImplementation(() => reply({ ...fixture("context"), status: "failed", finished_at: "2026-11-26T14:00:01Z" }));
  await emit("run.finished");
  await flush();
  expect(root.querySelector(".compaction-failed")?.textContent).toContain("failed before a summary attempt");
  expect(button("Compact now").disabled).toBe(false);
});

test("the transcript tail shows a running compaction, then its failure", async () => {
  const s = store();
  const id = "c0ffee00000000000000000000000002";
  requestedFor(s, id).value = { at: Date.parse("2026-11-26T14:00:00Z") };
  await mount(<CompactionStatus store={s} conversationId={id} state={{ ...fixture("context"), pending: true, status: "pending" }} />);
  expect(root.querySelector(".compaction-status")?.textContent).toBe("Compacting context…");
  const failed = { ...fixture("context"), status: "failed", finished_at: "2026-11-26T14:00:02Z", last_attempt: { status: "failed", attempts: 1, through: 9, error: "summary oversized", finished_at: "2026-11-26T14:00:02Z" } };
  await mount(<CompactionStatus store={s} conversationId={id} state={failed} />);
  expect(root.querySelector(".compaction-status")?.textContent).toBe("Compaction failed: summary oversized");
  requestedFor(s, id).value = null;
  await flush();
  expect(root.querySelector(".compaction-status")).toBeNull();
});

test("compact is hidden without the context.compact capability", async () => {
  const unregister = installAgent();
  try {
    expect(dispatch("compact", "", { profileId: "default", conversationId: conv.id }, ["context"])).toBe(false);
  } finally {
    unregister();
  }
});

test("cache read share uses the §3.4 formula; calls without counters read Not reported", async () => {
  expect(readShare([{ input: 100, output: 5, cache_read: 300, cache_write: 100 }])).toBeCloseTo(0.6);
  expect(readShare([{ input: 100, output: 5 }])).toBeNull();
  expect(readShare([{ input: 100, output: 5 }, { input: 1200, output: 210, cache_read: 40100, cache_write: 0 }])).toBeCloseTo(40100 / 41300);

  await panel({ kind: "run", conversationId: conv.id, runId: runID });
  expect(fact("Cache hit")).toBe("97 %");
  const calls = Array.from(root.querySelectorAll(".pcalls .row")).map((r) => [r.querySelector(".lbl")!.textContent, r.querySelector(".trail")!.textContent]);
  expect(calls).toEqual([
    ["codex/gpt-5.5", "41k → 380 · 2.5 s"],
    ["anthropic/claude-opus-5-5", "1.2k → 210 · 1.9 s"],
  ]);
  expect(text()).not.toMatch(/\$/);

  const silent = fixture("run_events");
  silent.events[2].usage = { input: 1200, output: 210 };
  app.RunEvents.mockImplementation(() => reply(silent));
  await emit("run.finished");
  await flush();
  expect(fact("Cache hit")).toBe("Not reported");
});

test("the Run panel shows requested → served when another model answered", async () => {
  const events = fixture("run_events");
  events.events[2].detail = "anthropic/claude-opus-5-5→claude-sonnet-5 in=1200 out=210 cache_read=40100 cache_write=0";
  app.RunEvents.mockImplementation(() => reply(events));
  await panel({ kind: "run", conversationId: conv.id, runId: runID });
  expect(root.querySelectorAll(".pcalls .row .lbl")[1].textContent).toBe("anthropic/claude-opus-5-5 → claude-sonnet-5");
  expect(fact("Models")).toBe("codex/gpt-5.5, anthropic/claude-opus-5-5 → claude-sonnet-5");
});

test("the Run panel keeps its run when a newer one starts", async () => {
  await panel({ kind: "run", conversationId: conv.id, runId: runID });
  const newer = fixture("timings");
  newer.runs.unshift({ ...newer.runs[0], run_id: "a11ce000000000000000000000000011", started_ns: newer.runs[0].started_ns + 3_600_000_000_000 });
  app.Timings.mockImplementation(() => reply(newer));
  const before = root.querySelector(".ptitle")!.textContent;
  await emit("run.started");
  await flush();
  expect(app.Timings).toHaveBeenCalledTimes(2);
  expect(root.querySelector(".ptitle")!.textContent).toBe(before);
  expect(app.RunEvents).toHaveBeenLastCalledWith("default", conv.id, runID);
});

test("Inspect tools fetches only on click", async () => {
  agentTab.value = "mcp";
  await mount(<AgentSection store={store()} />);
  expect(app.MCPConnections).toHaveBeenCalledTimes(1);
  expect(text()).toContain("2 connections · 1 error");
  expect(text()).toContain("McpCredentialsUnavailable");
  expect(app.MCPTools).not.toHaveBeenCalled();
  await click(root.querySelector(".mcp-connection button")!);
  expect(app.MCPTools).toHaveBeenCalledTimes(1);
  expect(app.MCPTools).toHaveBeenCalledWith("default", "linear");
  expect(text()).toContain("list_issues — List issues.");
});

test("Agent skills list the profile collection and open SKILL.md on request", async () => {
  agentTab.value = "skills";
  await mount(<AgentSection store={store()} />);
  expect(app.Skills).toHaveBeenCalledWith("default", "");
  expect(app.Skill).not.toHaveBeenCalled();
  await click(button("View"));
  expect(app.Skill).toHaveBeenCalledWith("default", "", "exa-search");
  expect(root.querySelector(".agent-skill pre")!.textContent).toContain("# Exa");
});
