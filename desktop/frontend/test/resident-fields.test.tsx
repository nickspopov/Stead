// Resident settings fields and heartbeat controls against mocked bindings.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Job, ResidentSettings, ResidentSettingsView } from "../src/bridge/types";
import { ResidentFields } from "../src/resident/fields";
import { ResidentHeartbeatControls } from "../src/resident/heartbeat";
import { info } from "../src/shell/data";
import { connection, home } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data });
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let jobs: Job[];

const base = (): ResidentSettings => ({
  slack: { dm: false, mentions: false },
  autoReply: true,
  prompt: "",
  agreement: false,
  budgetTokens: 120000,
  tailTokens: 24000,
  segmentTokens: 16000,
  foldTokens: 2000,
  mergeFanIn: 4,
  instructions: { communication: true, folding: true, recall: true, memory: true, heartbeat: true, selfManagement: true },
});
const view = (over: Partial<ResidentSettingsView> = {}): ResidentSettingsView => ({
  mode: "on",
  epoch: 1,
  revision: "rev1",
  settings: base(),
  units: { budgetTokens: "estimated tokens of the visible context" },
  applies: "A change starts no run and wakes nothing.",
  instructions: "# Instructions\nexact text",
  slackEnabled: false,
  prewarm: "unsupported",
  ...over,
});
const resident = { id: "res", mode: "on" as const, epoch: 2 };
const job = (over: Partial<Job> = {}): Job => ({
  id: "job1",
  name: "Heartbeat",
  kind: "heartbeat",
  conversation_id: "res",
  interval_seconds: 3600,
  enabled: true,
  cancelled: false,
  delivery_mode: "steer",
  source: "owner",
  ...over,
});

beforeEach(() => {
  jobs = [];
  app = {
    ResidentSave: vi.fn<Handler>((p, req) => reply({ ...view(), settings: (req as { settings: ResidentSettings }).settings, instructions: "<b>preview</b>" }, p as string)),
    ResidentHeartbeat: vi.fn<Handler>((p) => reply({ job_id: "job9" }, p as string)),
    Jobs: vi.fn<Handler>((p) => reply({ jobs }, p as string)),
    JobControl: vi.fn<Handler>((p) => reply({ status: "settled" }, p as string)),
    SetModel: vi.fn<Handler>(),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = { slack_enabled: false, capabilities: ["job.pause", "job.resume", "job.cancel"] } as never;
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function flush(ms = 0) {
  await act(async () => {
    if (ms) await new Promise((r) => setTimeout(r, ms));
    for (let i = 0; i < 20; i++) await Promise.resolve();
  });
}
const show = async (node: preact.ComponentChild) => {
  await act(() => render(node, root));
  await flush();
};
const button = (text: string) => Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent?.includes(text));
const input = <T extends HTMLElement>(id: string) => root.querySelector<T>(`#${id}`)!;
const type = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  el.value = value;
  await act(() => void el.dispatchEvent(new Event("input", { bubbles: true })));
};
const click = async (el: HTMLElement) => {
  await act(() => el.click());
  await flush();
};

test("unchanged settings show the view's exact block, prewarm honestly and no daemon call", async () => {
  info.value = { slack_enabled: true, capabilities: [] } as never;
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view()} settings={base()} onChange={onChange} disabled={false} />);
  expect(root.querySelector("pre")!.textContent).toBe("# Instructions\nexact text");
  expect(root.textContent).toContain("Unavailable");
  expect(root.textContent).toContain("does not keep the provider cache warm");
  expect(root.textContent).toContain("estimated tokens of the visible context");
  expect(root.querySelector("#rf-dm")).toBeNull();
  expect(app.ResidentSave).not.toHaveBeenCalled();
  await click(input("rf-i-recall"));
  expect(onChange).toHaveBeenLastCalledWith({ ...base(), instructions: { ...base().instructions, recall: false } });
  await click(input("rf-agreement"));
  expect(onChange).toHaveBeenLastCalledWith({ ...base(), agreement: true });
});

test("a changed draft is previewed by the daemon and shown as text only for that draft", async () => {
  const draft = { ...base(), instructions: { ...base().instructions, recall: false } };
  await show(<ResidentFields profileId="default" view={view()} settings={draft} onChange={() => {}} disabled={false} />);
  expect(root.querySelector("pre")).toBeNull();
  expect(root.textContent).toContain("Updating the preview");
  await flush(300);
  expect(app.ResidentSave).toHaveBeenCalledTimes(1);
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "rev1", settings: draft, preview: true });
  const pre = root.querySelector("pre")!;
  expect(pre.textContent).toBe("<b>preview</b>");
  expect(pre.querySelector("b")).toBeNull();

  app.ResidentSave.mockImplementation(() => Promise.reject(JSON.stringify({ code: "invalid_request", message: "resident settings: fold must be smaller than the segment", retryable: false })));
  await show(<ResidentFields profileId="default" view={view()} settings={{ ...draft, foldTokens: 99999 }} onChange={() => {}} disabled={false} />);
  await flush(300);
  expect(root.querySelector("[role=alert]")!.textContent).toContain("fold must be smaller");
  expect(root.querySelector("pre")).toBeNull();
});

test("an empty block says so; disabled fields stay readable; Slack shows only when enabled", async () => {
  info.value = { slack_enabled: false, capabilities: [] } as never;
  const settings = { ...base(), prompt: "Be brief." };
  await show(<ResidentFields profileId="default" view={view({ mode: "off", slackEnabled: true, instructions: "", settings })} settings={settings} onChange={() => {}} disabled />);
  expect(root.querySelector("pre")).toBeNull();
  expect(root.textContent).toContain("no Instructions block");
  expect(input<HTMLTextAreaElement>("rf-prompt").disabled).toBe(true);
  expect(input<HTMLTextAreaElement>("rf-prompt").value).toBe("Be brief.");
  expect(input<HTMLInputElement>("rf-dm").disabled).toBe(true);
  expect(root.textContent).toContain("9 of 65,536 bytes");
});

test("an existing heartbeat is managed with job controls; opening schedules nothing", async () => {
  jobs = [job(), job({ id: "other", conversation_id: "elsewhere" })];
  await show(<ResidentHeartbeatControls profileId="default" resident={resident} disabled={false} />);
  expect(root.querySelectorAll(".rh-job")).toHaveLength(1);
  expect(button("Schedule heartbeat")).toBeUndefined();
  expect(root.textContent).toContain("already scheduled");
  expect(app.ResidentHeartbeat).not.toHaveBeenCalled();
  expect(app.SetModel).not.toHaveBeenCalled();
  await click(button("Pause")!);
  expect(app.JobControl.mock.calls[0].slice(2)).toEqual(["job1", "pause"]);
});

test("scheduling needs consent and a prompt, and a retry after an unknown outcome reuses the request", async () => {
  await show(<ResidentHeartbeatControls profileId="default" resident={resident} disabled={false} />);
  const schedule = () => button("Schedule heartbeat") ?? button("Try again")!;
  expect(schedule().disabled).toBe(true);
  await type(input("rh-prompt"), "  Check in.  ");
  expect(schedule().disabled).toBe(true);
  await click(input("rh-consent"));
  expect(schedule().disabled).toBe(false);

  app.ResidentHeartbeat.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "connection lost", retryable: true })));
  await click(schedule());
  expect(root.textContent).toContain("Outcome unknown");
  expect(input<HTMLTextAreaElement>("rh-prompt").disabled).toBe(true);
  await click(button("Try again")!);
  expect(app.ResidentHeartbeat).toHaveBeenCalledTimes(2);
  const [first, second] = app.ResidentHeartbeat.mock.calls.map((c) => c[1] as Record<string, unknown>);
  expect(second).toEqual(first);
  expect(first).toMatchObject({ id: "res", epoch: 2, name: "Heartbeat", prompt: "Check in.", interval_seconds: 3600, confirm: true });
  expect(root.textContent).toContain("nothing runs now");
});

test("a Resident that is not On cannot schedule", async () => {
  await show(<ResidentHeartbeatControls profileId="default" resident={{ ...resident, mode: "off" }} disabled />);
  expect(root.textContent).toContain("only while it is On");
  expect(button("Schedule heartbeat")!.disabled).toBe(true);
  expect(input<HTMLInputElement>("rh-consent").disabled).toBe(true);
});

test("job controls are disabled with a reason while the Resident is not On", async () => {
  jobs = [job()];
  await show(<ResidentHeartbeatControls profileId="default" resident={{ ...resident, mode: "stopping" }} disabled />);
  expect(root.textContent).toContain("paused, resumed or cancelled only while it is On");
  for (const label of ["Pause", "Cancel"]) expect(button(label)!.disabled).toBe(true);
  await click(button("Pause")!);
  expect(app.JobControl).not.toHaveBeenCalled();
});
