// W8 Now page (spec §3.3), fed by the local API fixtures. Done checks: the
// groups from a fixture with running roots, subagents, a shell, one queued
// conversation and jobs; finished subagents only from the last 24 h, latest
// first, folded by default; no finished shells; every row navigates; Stop, Cancel queued and the job
// controls go through the existing sheets and receipts; the idle sentence; the
// 30 s job refresh runs only while the page is shown and the window visible.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info, Job, Shell, WorkTree } from "../src/bridge/types";
import { installJobs } from "../src/jobs/index";
import { NowPage } from "../src/now/index";
import { agentLine, buildNow, workingRoots, finishedWindowMs, jobLine, nowSentence, schedule } from "../src/now/model";
import { panelStack } from "../src/panel/state";
import { info } from "../src/shell/data";
import { section } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { stopSheet } from "../src/stop/sheet";
import { queueSheet } from "../src/work/cancel-queued";
import { refreshWork } from "../src/work/state";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8")); // npm test runs in desktop/frontend

const ui = "c0ffee00000000000000000000000001"; // root of fixture("work") and owner of fixture("shells")
const core = "c0ffee000000000000000000000000c0";
const cutover = "c0ffee000000000000000000000000cc";
const runUI = "a11ce000000000000000000000000010";
const researcher = "c4110000000000000000000000000003";
const summarizer = "c4110000000000000000000000000004";
const liveShell = "5be11000000000000000000000000052";
const heartbeat = "j0b00000000000000000000000000032";
const morning = "j0b00000000000000000000000000031";

const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();

/** work is the fixture tree with finish times: fetcher finished 10 min ago, summarizer an hour ago. */
function work(): WorkTree {
  const tree = fixture("work") as WorkTree;
  const finished: Record<string, string> = { summarizer: iso(3_600_000), fetcher: iso(600_000) };
  return { ...tree, agents: tree.agents.map((a) => (finished[a.name] ? { ...a, finished_at: finished[a.name] } : a)) };
}

function conversations(): Conversation[] {
  const model = { provider: "anthropic", model: "claude-opus-5-5" };
  return [
    { id: ui, title: "UI v2 — design round", origin: "local", writable: true, model, active: true, last_run: { id: runUI, status: "running", started_at: iso(73_000) } },
    { id: core, title: "core", origin: "local", writable: true, model, active: true, last_run: { id: "run-core", status: "running", started_at: iso(242_000) } },
    { id: cutover, title: "Release v0.0.12 cutover", origin: "local", writable: true, model, active: false, queued: 1, last_run: { id: "run-cut", status: "completed" } },
  ];
}

function shells(): Shell[] {
  const [finished, running] = fixture("shells").shells as Shell[];
  return [{ ...finished, conversation_id: core, finished_at: iso(60_000) }, running];
}

const queueItem = { work_id: "4b1d0000000000000000000000000009", mode: "queue", preview: { text: "after the release, check Slack images", bytes: 64 }, created_at: iso(30_000) };

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
const handlers: ((e: Envelope) => void)[] = [];
let root: HTMLElement;
let generationNo = 0;
let jobs: Job[];
let visible: DocumentVisibilityState = "visible";

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: generationNo, profile_id: profile, data: structuredClone(data) });
const receipt = (rid: unknown, type: string, status = "settled") => ({ request_id: rid, command_id: "cmd-" + String(rid), type, conversation_id: "c", status });

beforeEach(() => {
  vi.setSystemTime(new Date(2026, 0, 15, 12)); // Keep the hour-old finish on the same local day.
  generationNo += 1; // a fresh generation gives every test fresh profile stores
  handlers.length = 0;
  jobs = fixture("jobs").jobs as Job[];
  app = {
    Jobs: vi.fn<Handler>(() => reply({ jobs })),
    ProfileWork: vi.fn<Handler>(() => reply({ trees: [work()] })),
    ProfileShells: vi.fn<Handler>(() => reply({ shells: shells() })),
    Snapshot: vi.fn<Handler>((_p, c) => {
      const s = fixture("snapshot");
      return reply({ ...s, conversation: { ...s.conversation, id: c }, queue: { ...s.queue, items: c === cutover ? [queueItem] : [] } });
    }),
    JobControl: vi.fn<Handler>((_p, rid, id, action) => {
      jobs = jobs.map((j) => (j.id !== id ? j : action === "cancel" ? { ...j, cancelled: true } : { ...j, enabled: action === "resume" }));
      return reply(receipt(rid, "job." + String(action)));
    }),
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
  visible = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visible });
  store().conversations.value = conversations();
  section.value = "now";
  panelStack.value = [];
  stopSheet.value = null;
  queueSheet.value = null;
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  vi.useRealTimers();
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

async function mountNow() {
  await refreshWork(store());
  await act(() => {
    render(<NowPage />, root);
  });
  await flush();
}

const store = () => profileStore("default");
const row = (id: string) => root.querySelector<HTMLElement>(`.nrow[data-id="${id}"]`)!;
const group = (label: string) => root.querySelector(`[role=group][aria-label="${label}"]`);
const button = (label: string, within: ParentNode = root) => Array.from(within.querySelectorAll("button")).find((b) => b.textContent?.trim() === label);

async function click(el: Element | undefined | null) {
  expect(el).toBeTruthy();
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

test("model: groups, counts, the lede and schedules", () => {
  const now = Date.now();
  const trees = [work()];
  const m = buildNow(conversations(), trees, shells(), fixture("jobs").jobs, now);
  expect(m.running.map((r) => r.conversation.id)).toEqual([ui, core]);
  expect(m.running[0].agents.map((a) => a.id)).toEqual([researcher]);
  expect(m.running[0].shells.map((s) => s.id)).toEqual([liveShell]);
  expect(m.waiting.map((c) => c.id)).toEqual([cutover]);
  expect(m.scheduled.map((j) => j.id)).toEqual([morning, heartbeat]); // by next run, none last
  expect(m.finishedAgents.map((f) => f.agent.name)).toEqual(["fetcher", "summarizer"]); // latest first
  expect(m.running.flatMap((r) => r.shells).map((s) => s.command)).not.toContain("npm test"); // a finished shell is not shown
  expect(nowSentence("Stead", m.counts)).toBe("Stead is working in 2 conversations · 1 subagent · 1 shell");

  // A root whose run ended but whose subagent still runs stays in Running.
  const idleRoot = conversations().map((c) => (c.id === ui ? { ...c, active: false } : c));
  expect(buildNow(idleRoot, trees, [], [], now).running.map((r) => r.conversation.id)).toEqual([ui, core]);
  // So does one with only a shell of its subagent left.
  const settledTrees = trees.map((t) => ({ ...t, agents: t.agents.map((a) => ({ ...a, status: "completed" })) }));
  const childShell = { ...shells()[1], conversation_id: researcher };
  expect([...workingRoots(settledTrees, [childShell])]).toEqual([ui]);
  expect([...workingRoots(settledTrees, [{ ...childShell, running: false }])]).toEqual([]);
  // A waiting subagent (its commands still run) stays in Running, not Finished.
  const waitingTrees = trees.map((t) => ({ ...t, agents: t.agents.map((a) => (a.name === "summarizer" ? { ...a, status: "waiting" } : a)) }));
  const waiting = buildNow(conversations(), waitingTrees, [], [], now);
  expect(waiting.running.flatMap((r) => r.agents.map((a) => a.name))).toContain("summarizer");
  expect(waiting.finishedAgents.map((f) => f.agent.name)).toEqual(["fetcher"]);
  // A pending subagent is unsettled too; a deleted one is not finished work.
  const pendingTrees = trees.map((t) => ({ ...t, agents: t.agents.map((a) => (a.name === "summarizer" ? { ...a, status: "pending" } : a.name === "fetcher" ? { ...a, status: "deleted" } : a)) }));
  const pending = buildNow(conversations(), pendingTrees, [], [], now);
  expect(pending.running.flatMap((r) => r.agents.map((a) => a.name))).toEqual(["researcher", "summarizer"]);
  expect(pending.finishedAgents).toEqual([]);
  // Only a running child's elapsed time grows with the time since the fetch.
  const summary = waitingTrees[0].agents.find((a) => a.name === "summarizer")!;
  expect(agentLine(summary, 60_000)).toBe("waiting · kimi-k2 · 12.0 s · 2 steps");
  // Finished subagents are the rolling 24 h before now; one without a finish time is not shown.
  const at = (ms: number) => new Date(now - ms).toISOString();
  const aged = (finished: Record<string, string | undefined>) =>
    buildNow([], [{ ...trees[0], agents: trees[0].agents.map((a) => ({ ...a, finished_at: finished[a.name] })) }], [], [], now).finishedAgents.map((f) => f.agent.name);
  expect(aged({ summarizer: at(finishedWindowMs), fetcher: at(finishedWindowMs + 1) })).toEqual(["summarizer"]);
  expect(aged({ summarizer: undefined, fetcher: at(1000) })).toEqual(["fetcher"]);

  const evening = new Date(now);
  evening.setHours(21, 30, 0, 0);
  const next = { ...jobs[1], next_at: evening.toISOString() };
  expect(nowSentence("Stead", { conversations: 0, subagents: 0, shells: 0 }, next, evening.getTime() - 60_000)).toMatch(/^Stead is idle\. Next: heartbeat at 21:30 [A-Z]{2,5}[+-]?\d*\.$/);
  expect(nowSentence("Stead", { conversations: 0, subagents: 0, shells: 0 })).toBe("Stead is idle.");

  expect(schedule({ ...jobs[1], interval_seconds: 1800 })).toBe("every 30 min");
  expect(schedule({ ...jobs[1], interval_seconds: 3600 })).toBe("hourly");
  expect(schedule({ ...jobs[0], cron: "0 9 * * *" })).toBe("daily 09:00");
  expect(schedule(jobs[0])).toBe("cron 0 9 * * 1-5");
  expect(schedule({ ...jobs[0], kind: "once", cron: undefined })).toBe("once");
  expect(jobLine({ ...jobs[1], enabled: false })).toBe("every 5 min · paused");
  expect(jobLine(jobs[1])).toBe("every 5 min · no next run");
});

test("the page shows Running, Waiting, Scheduled and folded Finished subagents from the fixtures", async () => {
  await mountNow();
  expect(root.querySelector("h1")!.textContent).toBe("Now");
  expect(root.querySelector(".lede")!.textContent).toBe("Stead is working in 2 conversations · 1 subagent · 1 shell");
  expect(row(ui).textContent).toContain("run 1m 13s");
  expect(row(researcher).textContent).toMatch(/running · gpt-5\.5 · 1m 2\ds · 7 steps/);
  expect(row(liveShell).textContent).toContain("python -m http.server 8000");
  expect(group("Waiting")!.textContent).toContain("1 queued message · “after the release, check Slack images”");
  expect(group("Scheduled")!.textContent).toContain("morning-brief");
  expect(group("Scheduled")!.textContent).toContain("every 5 min");
  // No finished shells; Finished subagents is folded with its full count, then latest first.
  expect(group("Finished today")).toBeNull();
  expect(row("5be11000000000000000000000000051")).toBeNull();
  const toggle = group("Finished subagents")!.querySelector("button")!;
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(toggle.textContent).toBe("Finished subagents2Last 24h");
  expect(row(summarizer)).toBeNull();
  await click(toggle);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(Array.from(group("Finished subagents")!.querySelectorAll(".nrow")).map((r) => r.getAttribute("data-id"))).toEqual(["c4110000000000000000000000000007", summarizer]);
  expect(row(summarizer).textContent).toMatch(/subagent of UI v2 — design round · report ready · 12\.0 s · \d\d:\d\d \S+$/);
  // Stop only on running roots; no Stop on child rows.
  expect(button("Stop", row(ui))).toBeTruthy();
  expect(button("Stop", row(researcher))).toBeUndefined();
});

test("every row navigates: roots and waiting to the conversation, children to the side panel", async () => {
  await mountNow();
  const open = async (id: string) => {
    section.value = "now";
    panelStack.value = [];
    await click(row(id));
    expect(section.value).toBe("conversations");
    return { selected: store().selected.value, panel: panelStack.value.at(-1) };
  };
  expect(await open(ui)).toEqual({ selected: ui, panel: undefined });
  expect(await open(cutover)).toEqual({ selected: cutover, panel: undefined });
  await click(group("Finished subagents")!.querySelector("button"));
  expect(await open(researcher)).toEqual({ selected: ui, panel: { kind: "subagent", conversationId: ui, childId: researcher } });
  expect(await open(summarizer)).toEqual({ selected: ui, panel: { kind: "subagent", conversationId: ui, childId: summarizer } });
  expect(await open(liveShell)).toEqual({ selected: ui, panel: { kind: "shell", conversationId: ui, shellId: liveShell } });
  expect(await open(heartbeat)).toEqual({ selected: ui, panel: undefined });
  // Enter on a focused row opens it too.
  section.value = "now";
  await act(() => {
    row(core).dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  });
  expect(section.value).toBe("conversations");
  expect(store().selected.value).toBe(core);
});

test("a shell owned by a subagent runs under its root and opens in the owning child", async () => {
  const childShell = "5be11000000000000000000000000053";
  app.ProfileShells.mockImplementation(() => reply({ shells: [...shells(), { ...shells()[1], id: childShell, conversation_id: researcher, command: "pytest -x" }] }));
  await mountNow();
  expect(root.querySelector(".lede")!.textContent).toBe("Stead is working in 2 conversations · 1 subagent · 2 shells");
  expect(row(childShell).textContent).toContain("pytest -x");
  expect(buildNow(conversations(), [work()], [{ ...shells()[1], conversation_id: researcher }], [], Date.now()).running[0].shells.length).toBe(1);
  section.value = "now";
  await click(row(childShell));
  expect(section.value).toBe("conversations");
  expect(store().selected.value).toBe(ui);
  expect(store().childPath.value.map((c) => c.id)).toEqual([researcher]);
  expect(panelStack.value).toEqual([{ kind: "shell", conversationId: researcher, shellId: childShell }]);
});

test("Stop and Cancel queued open the existing sheets without navigating", async () => {
  await mountNow();
  await click(button("Stop", row(ui)));
  expect(stopSheet.value).toMatchObject({ conversationId: ui, runID: runUI });
  expect(section.value).toBe("now");
  await click(button("Cancel", row(cutover)));
  expect(queueSheet.value?.conversationId).toBe(cutover);
  expect(queueSheet.value?.items.map((i) => i.work_id)).toEqual([queueItem.work_id]);
  expect(section.value).toBe("now");
});

test("the Now page keeps schedules read-only while the Resident is off", async () => {
  const c = conversations()[0];
  jobs = jobs.map((job) => job.id === morning ? { ...job, conversation_id: c.id } : job);
  store().conversations.value = [{ ...c, writable: false, resident: { mode: "off", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } } }];
  await mountNow();
  expect(button("Pause", row(morning))?.disabled).toBe(true);
  expect(button("Cancel", row(morning))?.disabled).toBe(true);
});

test("pause, resume and cancel go through job receipts with stable request ids", async () => {
  await mountNow();
  await click(button("Pause", row(morning)));
  const [p, rid, job, action] = app.JobControl.mock.calls[0];
  expect([p, job, action]).toEqual(["default", morning, "pause"]);
  expect(String(rid)).toMatch(/^desktop-/);
  expect(row(morning).textContent).toContain("paused"); // from the refetched list
  await click(button("Resume", row(morning)));
  expect(app.JobControl.mock.calls[1][3]).toBe("resume");
  expect(row(morning).textContent).toContain("next ");

  // An unknown outcome is shown on the row and the retry reuses the request id.
  app.JobControl.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon unreachable", retryable: true })));
  await click(button("Pause", row(morning)));
  expect(row(morning).textContent).toContain("Outcome unknown");
  await click(button("Pause", row(morning)));
  expect(app.JobControl.mock.calls[3][1]).toBe(app.JobControl.mock.calls[2][1]);
  expect(row(morning).textContent).toContain("paused");

  // Cancel asks first; Keep sends nothing.
  await click(button("Cancel", row(heartbeat)));
  expect(document.body.textContent).toContain("an occurrence already running continues");
  await click(button("Keep", document.body));
  expect(app.JobControl).toHaveBeenCalledTimes(4);
  await click(button("Cancel", row(heartbeat)));
  await click(button("Cancel job", document.body));
  expect(app.JobControl.mock.calls[4].slice(2)).toEqual([heartbeat, "cancel"]);
  expect(row(heartbeat)).toBeNull(); // a cancelled job leaves Scheduled
});

test("job controls are hidden without the capabilities", async () => {
  info.value = { ...(fixture("info") as Info), capabilities: (fixture("info") as Info).capabilities.filter((c) => !c.startsWith("job.")) };
  await mountNow();
  expect(button("Pause", row(morning))).toBeUndefined();
  expect(button("Cancel", row(morning))).toBeUndefined();
});

test("idle: Nothing is running and the next job in the lede", async () => {
  store().conversations.value = conversations().map((c) => ({ ...c, active: false, queued: 0 }));
  app.ProfileWork.mockImplementation(() => reply({ trees: [] }));
  app.ProfileShells.mockImplementation(() => reply({ shells: [] }));
  jobs = [{ ...jobs[1], next_at: iso(-3_600_000) }];
  await mountNow();
  expect(group("Running")!.textContent).toContain("Nothing is running.");
  expect(root.querySelector(".lede")!.textContent).toMatch(/^Stead is idle\. Next: heartbeat at (\w{3} )?\d\d:\d\d \S+\.$/);
  expect(group("Waiting")).toBeNull();
  expect(group("Finished today")).toBeNull();
  expect(group("Finished subagents")).toBeNull();
});

test("jobs refresh every 30 s only while the page is shown and visible; job.occurred refreshes loaded jobs", async () => {
  const uninstall = installJobs();
  vi.useFakeTimers();
  await act(() => {
    render(<NowPage />, root);
  });
  expect(app.Jobs).toHaveBeenCalledTimes(1);
  await act(() => {
    vi.advanceTimersByTime(30_000);
  });
  expect(app.Jobs).toHaveBeenCalledTimes(2);
  visible = "hidden";
  await act(() => {
    vi.advanceTimersByTime(90_000);
  });
  expect(app.Jobs).toHaveBeenCalledTimes(2);
  visible = "visible";
  await act(() => {
    vi.advanceTimersByTime(30_000);
  });
  expect(app.Jobs).toHaveBeenCalledTimes(3);
  await act(() => {
    render(null, root);
  });
  await act(() => {
    vi.advanceTimersByTime(120_000);
  });
  expect(app.Jobs).toHaveBeenCalledTimes(3);
  vi.useRealTimers();
  await flush();

  const emit = (profile: string) =>
    act(() => handlers.slice().forEach((h) => h({ generation: generationNo, profile_id: profile, event: { ...fixture("events")[0], kind: "job.occurred", profile_id: profile } })));
  await emit("default");
  expect(app.Jobs).toHaveBeenCalledTimes(4);
  await emit("other");
  expect(app.Jobs).toHaveBeenCalledTimes(4);
  uninstall();
});
