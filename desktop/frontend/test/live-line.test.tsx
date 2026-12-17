// W5 (spec §5.3, §5.5): live status line, control row label and key matrix.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation, Info } from "../src/bridge/types";
import { register } from "../src/commands/dispatcher";
import { Composer } from "../src/composer/composer";
import { elapsed, LiveLine } from "../src/composer/live";
import { stepLabel } from "../src/transcript/labels";
import * as receipts from "../src/composer/receipts";
import { panelStack } from "../src/panel/state";
import { info } from "../src/shell/data";
import { running } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, transcript } from "../src/state/transcript";
import { stopSheet } from "../src/stop/sheet";
import { workData } from "../src/work/state";

const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));

const conv: Conversation = {
  id: "c1",
  title: "UI v2",
  origin: "local",
  writable: true,
  model: { provider: "p", model: "m" },
  active: true,
  last_run: { id: "r1", status: "running", started_at: new Date(Date.now() - 73_000).toISOString() },
};

let root: HTMLElement;
const cleanups: (() => void)[] = [];
beforeEach(() => {
  root = document.createElement("div");
  document.body.appendChild(root);
  running.value = {};
  stopSheet.value = null;
  panelStack.value = [];
  workData(profileStore("default")).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: true, error: "", fetchedAt: 0 };
});
afterEach(() => {
  render(null, root);
  root.remove();
  cleanups.splice(0).forEach((f) => f());
  vi.useRealTimers();
});

const live = () => root.querySelector<HTMLElement>("[data-probe=live-line]");
const mount = async (c = conv) => act(() => render(h(LiveLine, { profileId: "default", conversation: c }), root));

test("the activity is labels.ts verb · object of the running cell", () => {
  expect(stepLabel('out = await bash("""cd /x && npm test\n""")')).toEqual({ verb: "bash", object: "npm test" });
  expect(stepLabel("print(open('/home/a/notes.md').read())").verb).toBe("Read");
});

test("elapsed ticks in whole seconds", () => {
  expect([elapsed(0), elapsed(14_900), elapsed(73_000), elapsed(7_500_000)]).toEqual(["0 s", "14 s", "1m 13s", "2h 05m"]);
});

test("the line is hidden while idle and appears with run.started (the running signal)", async () => {
  await mount();
  expect(live()).toBeNull();
  await act(() => {
    running.value = { default: ["c1"] };
  });
  expect(live()!.textContent).toContain("Working1m 13s");
  expect(live()!.textContent).toContain("Waiting for model · 0 s");
});

test("only a reported delay marks the running model as late", async () => {
  running.value = { default: ["c1"] };
  await mount({ ...conv, last_run: { ...conv.last_run!, model_delayed: true } });
  expect(live()!.textContent).toContain("Delayed");
  expect(live()!.textContent).toContain("No model output yet");
  await mount();
  expect(live()!.textContent).not.toContain("Delayed");
});

test("it shows the newest tool.started activity and the timer changes only its text", async () => {
  vi.useFakeTimers();
  running.value = { default: ["c1"] };
  const t = transcript("default", "c1");
  t.items.value = [
    { kind: "row", key: "m:5", order: 5, row: { id: 5, kind: "step", step: { call_id: "k2", tool_name: "python_repl", status: "running", code: { text: 'await bash("""screencapture -x -o\n""")', bytes: 30, truncated: false } } } },
  ] as never;
  t.previews.value = new Map([
    ["k1", { call_id: "k1", run_id: "r1", tool_name: "python_repl", status: "ok", seq: 1 }],
    ["k2", { call_id: "k2", run_id: "r1", tool_name: "python_repl", status: "running", seq: 2 }],
  ]);
  await mount();
  expect(live()!.querySelector(".live-verb")!.textContent).toBe("bash");
  expect(live()!.querySelector(".live-object")!.textContent).toBe("screencapture -x -o");
  const before = live()!.querySelector(".live-clock")!.textContent;
  const node = live()!.querySelector(".live-object");
  await act(() => {
    vi.advanceTimersByTime(2000);
  });
  expect(live()!.querySelector(".live-clock")!.textContent).not.toBe(before);
  expect(live()!.querySelector(".live-object")).toBe(node);
  t.previews.value = new Map();
  t.items.value = [];
});

test("running subagents and shells show as avatars (max 3, then +N) that open the side panel; no run means no Stop", async () => {
  const agent = (id: string, name: string) => ({ id, parent_id: "c1", depth: 1, name, status: "running", model: "m", tool_count: 1, elapsed_seconds: 5 });
  workData(profileStore("default")).value = {
    ...workData(profileStore("default")).value,
    trees: [{ root_id: "c1", agents: [agent("a1", "designer-fable"), agent("a2", "po-astra"), agent("a3", "third")] }],
    shells: [{ id: "s1", conversation_id: "c1", command: "go test ./...", pid: 1, status: "running", running: true, exit_code: null, persistent: false, cwd: "/", generation: 1, created_at: "" }],
  };
  await mount({ ...conv, active: false, last_run: undefined });
  expect(live()!.textContent).toContain("Running3 subagents · 1 shell");
  expect(live()!.querySelectorAll(".live-kid").length).toBe(3);
  expect(live()!.querySelector(".live-more")!.textContent).toBe("+1");
  expect(live()!.querySelector(".live-stop")).toBeNull();
  await act(() => (live()!.querySelector<HTMLButtonElement>(".live-kid")!).click());
  expect(panelStack.value).toEqual([{ kind: "subagent", conversationId: "c1", childId: "a1" }]);
});

test("a waiting or pending subagent keeps the line up after the run", async () => {
  const agent = (id: string, status: string) => ({ id, parent_id: "c1", depth: 1, name: id, status, model: "m", tool_count: 1, elapsed_seconds: 5 });
  workData(profileStore("default")).value = {
    ...workData(profileStore("default")).value,
    trees: [{ root_id: "c1", agents: [agent("a1", "waiting"), agent("a2", "pending"), agent("a3", "completed"), agent("a4", "deleted")] }],
  };
  await mount({ ...conv, active: false, last_run: undefined });
  expect(live()!.textContent).toContain("Waiting2 subagents");
  expect(live()!.querySelectorAll(".live-kid").length).toBe(2);
});

test("Stop lives in the line and opens the scoped stop sheet frozen to the run", async () => {
  cleanups.push(register({ id: "stop", title: "Stop", capability: "conversation.stop", run: () => {} }));
  info.value = { capabilities: ["conversation.stop"] } as unknown as Info;
  home.value = { home: "/h" } as never;
  connection.value = "connected";
  profileStore("default").conversations.value = [conv];
  running.value = { default: ["c1"] };
  await mount();
  const stop = live()!.querySelector<HTMLButtonElement>(".live-stop")!;
  expect(stop.textContent).toBe("Stop");
  expect(stop.disabled).toBe(false);
  await act(() => stop.click());
  expect(stopSheet.value).toMatchObject({ profileId: "default", conversationId: "c1", runID: "r1" });
});

test("the primary button says what Enter does: Send idle, Steer running, Queue with images while running", async () => {
  const label = async (active: boolean, images: string[]) => {
    const c = receipts.create(() => "r", () => Promise.resolve(), { attachments: () => images });
    await act(() => render(h(Composer, { profileId: "default", conversation: { ...conv, active }, composer: c, capabilities: [] }), root));
    const out = [root.querySelector(".send")!.textContent, root.querySelector("textarea")!.placeholder, root.querySelector(".composer-keys")!.textContent];
    await act(() => render(null, root));
    return out;
  };
  expect(await label(false, [])).toEqual(["Send", "Message Stead…", "↵ Send · ⇧↵ New line"]);
  expect(await label(true, [])).toEqual(["Steer", "Steer Stead while it works…", "↵ Steer · ⇧⌘↵ Queue"]);
  expect(await label(true, ["img"])).toEqual(["Queue", "Message Stead for the next turn…", "↵ Queue"]);
});

test("the run clock adopts the stored run start once the list reports it (same source as the ledger header)", async () => {
  vi.useFakeTimers();
  const idle = { ...conv, active: false, last_run: { id: "r0", status: "completed" as const, started_at: new Date(Date.now() - 600_000).toISOString() } };
  running.value = { default: ["c1"] };
  await mount(idle);
  expect(live()!.querySelector(".live-clock")!.textContent).toBe("0 s");
  await mount({ ...conv, last_run: { id: "r1", status: "running", started_at: new Date(Date.now() - 185_000).toISOString() } });
  expect(live()!.querySelector(".live-clock")!.textContent).toBe("3m 05s");
});
