// FE-9: shell tails, stop and cancel queued, fed
// by the local API fixtures. Done checks: the tail polls at 1 s only while
// visible and stops when hidden; the stop sheet freezes the run id and shows
// the stale-target message; cancel-queued previews ids and reports per-id
// outcome (child Stop: test/panel.test.tsx). Carried over from ui.test.js: a
// Slack stop sends an empty expected run id.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info, Shell } from "../src/bridge/types";
import { available, dispatch } from "../src/commands/dispatcher";
import { info } from "../src/shell/data";
import { installKeys } from "../src/shell/keys";
import { activeProfileId, connection, home, profiles, profileStore } from "../src/state/profile";
import { openStop, stopSheet } from "../src/stop/sheet";
import { queueSheet } from "../src/work/cancel-queued";
import { installWork } from "../src/work/index";
import { WorkSheets } from "../src/work/sheets";
import { runningSubagents, workData, workingRootsOf, workThrottleMs } from "../src/work/state";
import { ShellTailView } from "../src/work/tail";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8")); // npm test runs in desktop/frontend

const localID = "c0ffee00000000000000000000000001";
const slackID = "5a5a0000000000000000000000000002";
const runA = "a11ce000000000000000000000000010";

function conversations(): Conversation[] {
  return [
    { id: localID, title: "inbox", origin: "local", writable: true, model: { provider: "codex", model: "gpt-5.5" }, active: true, last_run: { id: runA, status: "running" } },
    { id: slackID, title: "DM", origin: "slack", writable: true, model: { provider: "codex", model: "gpt-5.5" }, active: true, last_run: { id: "slack-run", status: "running" } },
  ];
}

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
const handlers: ((e: Envelope) => void)[] = [];
let root: HTMLElement;
let uninstall: (() => void) | null = null;
let visibility: DocumentVisibilityState = "visible";

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const receipt = (type: string, rid: unknown, c: unknown, extra: object = {}) =>
  reply({ request_id: rid, command_id: "cmd-1", type, conversation_id: c, status: "settled", ...extra });

const profileWork = { trees: [fixture("work")] };

// Work fetches are throttled per profile store, which outlives a test: every
// test runs on fake timers an hour past the previous one.
let clock = Date.now();
const pastThrottle = () => vi.setSystemTime(Date.now() + workThrottleMs);

beforeEach(() => {
  vi.useFakeTimers();
  clock += 3_600_000;
  vi.setSystemTime(clock);
  handlers.length = 0;
  app = {
    ProfileWork: vi.fn<Handler>(() => reply(profileWork)),
    ProfileShells: vi.fn<Handler>(() => reply(fixture("shells"))),
    Snapshot: vi.fn<Handler>(() => reply(fixture("snapshot"))),
    Work: vi.fn<Handler>(() => reply(fixture("work"))),
    Shells: vi.fn<Handler>(() => reply(fixture("shells"))),
    ShellTail: vi.fn<Handler>(() => reply(fixture("shell_tail"))),
    Stop: vi.fn<Handler>((_p, rid, c) => reply({ ...fixture("receipt_stop"), request_id: rid, conversation_id: c })),
    CancelAgent: vi.fn<Handler>((_p, rid, c, child) => receipt("agent.cancel", rid, c, { scope: [child] })),
    CancelQueued: vi.fn<Handler>((_p, rid, c, ids) =>
      receipt("queue.cancel", rid, c, { detail: JSON.stringify(Object.fromEntries((ids as string[]).map((id, i) => [id, i === 0 ? "cancelled" : "not_pending"]))) }),
    ),
  };
  window.runtime = {
    EventsOn: (_name, fn) => {
      handlers.push(fn);
      return () => {
        const i = handlers.indexOf(fn);
        if (i >= 0) {
          handlers.splice(i, 1);
        }
      };
    },
  };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  profileStore("default").conversations.value = conversations();
  profileStore("default").selected.value = localID;
  stopSheet.value = null;
  queueSheet.value = null;
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(async () => {
  render(null, root);
  root.remove();
  uninstall?.();
  uninstall = null;
  await vi.runOnlyPendingTimersAsync();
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

async function mount(node: preact.ComponentChild) {
  await act(() => {
    render(node, root);
  });
  await flush();
}

const store = () => profileStore("default");
const text = () => document.body.textContent ?? "";
const button = (label: string) =>
  Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label)!;

async function click(el: Element) {
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

test("a running shell's tail polls every second only while visible and stops when hidden", async () => {
  vi.useFakeTimers();
  const shell: Shell = fixture("shells").shells[1];
  app.ShellTail.mockImplementation(() => reply({ ...fixture("shell_tail"), shell }));
  await mount(<ShellTailView profileId="default" shell={shell} />);
  expect(app.ShellTail).toHaveBeenCalledTimes(1);
  expect(app.ShellTail).toHaveBeenCalledWith("default", localID, shell.id, 40);
  expect(text()).toContain("live · polling");

  await act(() => {
    vi.advanceTimersByTime(3000);
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(4);

  visibility = "hidden";
  await act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await act(() => {
    vi.advanceTimersByTime(5000);
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(4);
  expect(text()).toContain("paused while hidden");

  visibility = "visible";
  await act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(5);
  await act(() => {
    vi.advanceTimersByTime(2000);
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(7);

  render(null, root);
  await act(() => {
    vi.advanceTimersByTime(5000);
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(7);
});

test("a finished shell's tail is read once and never polled", async () => {
  vi.useFakeTimers();
  await mount(<ShellTailView profileId="default" shell={fixture("shells").shells[0]} />);
  await act(() => {
    vi.advanceTimersByTime(5000);
  });
  expect(app.ShellTail).toHaveBeenCalledTimes(1);
  expect(text()).toContain("final output");
  expect(text()).toContain("Tests: 1 failed, 41 passed");
});

test("the stop sheet is frozen to its run and sends that run id", async () => {
  await mount(<WorkSheets />);
  await act(() => void openStop("default", localID));
  await flush();
  expect(text()).toContain(runA);
  expect(text()).toContain("Not affected: subagents, schedules and persistent shells");
  // A refresh that keeps run A running changes nothing.
  await act(() => void (store().conversations.value = conversations()));
  await click(button("Stop"));
  expect(app.Stop).toHaveBeenCalledTimes(1);
  expect(app.Stop.mock.calls[0].slice(2)).toEqual([localID, runA]);
  expect(stopSheet.value).toBeNull();
});

test("a newer run disables the stop confirmation with the stale-target message", async () => {
  await mount(<WorkSheets />);
  await act(() => void openStop("default", localID));
  await act(() => {
    store().conversations.value = conversations().map((c) => (c.id === localID ? { ...c, last_run: { id: "run-B", status: "running" as const } } : c));
  });
  await flush();
  const confirm = button("Stop");
  expect(confirm.disabled).toBe(true);
  expect(text()).toContain("The run changed; review and try again.");
  confirm.disabled = false; // a click that slips through must still be refused
  await click(confirm);
  expect(app.Stop).not.toHaveBeenCalled();
});

test("a stale_target reply shows the stale-target message and is never retried", async () => {
  app.Stop.mockImplementation(() => Promise.reject(JSON.stringify(fixture("error_stale_target"))));
  await mount(<WorkSheets />);
  await act(() => void openStop("default", localID));
  await click(button("Stop"));
  expect(text()).toContain("The run changed; review and try again.");
  expect(button("Stop").disabled).toBe(true);
  expect(app.Stop).toHaveBeenCalledTimes(1);
});

test("a Slack stop sends an empty expected run id", async () => {
  await mount(<WorkSheets />);
  await act(() => void openStop("default", slackID));
  await click(button("Stop"));
  expect(app.Stop).toHaveBeenCalledTimes(1);
  expect(app.Stop.mock.calls[0].slice(2)).toEqual([slackID, ""]);
});

test("cancel-queued previews the frozen ids and reports the outcome per id", async () => {
  uninstall = installWork();
  const items = [
    { work_id: "w-1", mode: "follow_up", preview: { text: "Then check ~/tmp", bytes: 31 }, created_at: "2026-11-26T10:00:21Z" },
    { work_id: "w-2", mode: "follow_up", preview: { text: "and the logs", bytes: 12 }, created_at: "2026-11-26T10:00:30Z" },
  ];
  const snap = fixture("snapshot");
  snap.queue.items = items;
  app.Snapshot.mockImplementation(() => reply(snap));
  await mount(<WorkSheets />);
  expect(dispatch("cancel-queued", "", { profileId: "default", conversationId: localID }, info.value!.capabilities)).toBe(true);
  await flush();
  expect(text()).toContain("w-1");
  expect(text()).toContain("Then check ~/tmp");
  expect(text()).toContain("w-2");
  // A newer queue state after opening does not change what is sent.
  snap.queue.items = [...items, { ...items[0], work_id: "w-3" }];
  await click(button("Cancel queued"));
  expect(app.CancelQueued).toHaveBeenCalledTimes(1);
  expect(app.CancelQueued.mock.calls[0].slice(2)).toEqual([localID, ["w-1", "w-2"]]);
  expect(document.querySelector('.queue-item[data-id="w-1"] .queue-outcome')!.textContent).toBe("Cancelled");
  expect(document.querySelector('.queue-item[data-id="w-2"] .queue-outcome')!.textContent).toContain("not cancelled");
  expect(text()).not.toContain("w-3");
});

test("a conversation the list reports as queued after the first load gets its queue read", async () => {
  store().conversations.value = [];
  store().selected.value = null;
  workData(store()).value = { ...workData(store()).value, queues: {} };
  uninstall = installWork();
  await flush();
  expect(workData(store()).value.queues[localID]).toBeUndefined();
  const calls = app.Snapshot.mock.calls.length;
  pastThrottle();
  await act(() => {
    store().conversations.value = conversations().map((c) => (c.id === localID ? { ...c, active: false, queued: 1 } : c));
  });
  await flush();
  expect(app.Snapshot.mock.calls.slice(calls).some((c) => c[1] === localID)).toBe(true);
  expect(workData(store()).value.queues[localID]?.[0].work_id).toBe("4b1d0000000000000000000000000001");
  // A list refresh with the same queued set does not refetch.
  const after = app.ProfileWork.mock.calls.length;
  await act(() => {
    store().conversations.value = [...store().conversations.value];
  });
  await flush();
  expect(app.ProfileWork.mock.calls.length).toBe(after);
});

test("profile-wide work loads trees, shells and queued input; running subagents and shells; child.changed refreshes", async () => {
  uninstall = installWork();
  await flush();
  expect(app.ProfileWork).toHaveBeenCalled();
  expect(app.ProfileShells).toHaveBeenCalled();
  expect(workData(store()).value.queues[localID]?.[0].work_id).toBe("4b1d0000000000000000000000000001");
  // one running subagent + one running (persistent) shell
  const data = workData(store()).value;
  expect(data.trees.flatMap((t) => t.agents).filter((a) => a.status === "running")).toHaveLength(1);
  expect(data.shells.filter((s) => s.running)).toHaveLength(1);

  const calls = app.ProfileWork.mock.calls.length;
  pastThrottle();
  await act(() => {
    for (const h of [...handlers]) {
      h({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "x:1", profile_id: "default", conversation_id: localID, kind: "child.changed" } });
    }
  });
  await flush();
  expect(app.ProfileWork.mock.calls.length).toBe(calls + 1);
});

test("a burst of work events within the throttle window costs one trailing fetch", async () => {
  uninstall = installWork();
  await flush();
  const calls = app.ProfileWork.mock.calls.length;
  const event = (seq: number): Envelope => ({ generation: 1, profile_id: "default", event: { seq, cursor: `x:${seq}`, profile_id: "default", conversation_id: localID, kind: "shell.changed" } });
  await act(() => {
    for (const seq of [1, 2, 3]) {
      for (const h of [...handlers]) {
        h(event(seq));
      }
    }
  });
  await flush();
  expect(app.ProfileWork.mock.calls.length).toBe(calls);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(workThrottleMs);
  });
  await flush();
  expect(app.ProfileWork.mock.calls.length).toBe(calls + 1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(workThrottleMs * 2);
  });
  await flush();
  expect(app.ProfileWork.mock.calls.length).toBe(calls + 1);
});

test("conversations with running subagents or shells: none is claimed after a failed read, which is repeated, or for a stopped agent", async () => {
  uninstall = installWork();
  await vi.advanceTimersByTimeAsync(workThrottleMs);
  activeProfileId.value = "default";
  profiles.value = [{ id: "default", name: "Stead" }];
  const change = async () => {
    [...handlers].forEach((h) => h({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "x:1", profile_id: "default", conversation_id: localID, kind: "shell.changed" } }));
    await vi.advanceTimersByTimeAsync(workThrottleMs);
  };
  await change();
  const before = workingRootsOf(store());
  expect(before.size).toBeGreaterThan(0);
  expect(runningSubagents(store())).toBeGreaterThan(0);
  await change();
  expect(workingRootsOf(store())).toBe(before); // the same set, so nothing rerenders
  // The last shell ended, but the read its event asked for fails.
  app.ProfileWork.mockImplementation(() => reply({ trees: [] }));
  app.ProfileShells.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "busy", retryable: true })));
  app.ProfileShells.mockImplementation(() => reply({ shells: [{ ...fixture("shells").shells[0], running: true, conversation_id: slackID }] }));
  await change();
  expect(workData(store()).value.trees.length).toBeGreaterThan(0); // kept, but no longer claimed to run
  expect([workData(store()).value.error, workingRootsOf(store()).size, runningSubagents(store())]).toEqual(["busy", 0, 0]);
  await vi.advanceTimersByTimeAsync(3000 + workThrottleMs);
  expect([workData(store()).value.error, [...workingRootsOf(store())]]).toEqual(["", [slackID]]);
  profiles.value = [{ id: "default", name: "Stead", state: "stopped" }];
  expect(workingRootsOf(store()).size).toBe(0);
  profiles.value = [];
});

test("stop and cancel-queued are registered and gated on daemon capabilities; ⌘. opens the stop sheet", async () => {
  uninstall = installWork();
  const caps = info.value!.capabilities;
  expect(available("stop", caps)).toBeTruthy();
  expect(available("cancel-queued", caps)).toBeTruthy();
  expect(available("stop", caps.filter((c) => c !== "conversation.stop"))).toBeUndefined();
  expect(available("cancel-queued", caps.filter((c) => c !== "queue.cancel"))).toBeUndefined();
  await mount(<WorkSheets />);
  const removeKeys = installKeys(); // ⌘. lives in the shell keymap
  await act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { code: "Period", key: ".", metaKey: true }));
  });
  removeKeys();
  await flush();
  expect(stopSheet.value?.runID).toBe(runA);
  expect(text()).toContain("Stop this conversation?");
});
