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
  foldTargetTokens: 0,
  mergeFanIn: 4,
  instructions: { communication: true, folding: true, recall: true, memory: true, heartbeat: true, selfManagement: true },
  prewarmDailyLimit: 0,
  prewarmMinutes: 0,
  voiceInstructions: "",
});
const view = (over: Partial<ResidentSettingsView> = {}): ResidentSettingsView => ({
  mode: "on",
  epoch: 1,
  revision: "rev1",
  settings: base(),
  units: { budgetTokens: "estimated tokens of the visible context" },
  applies: "A change starts no run and wakes nothing.",
  instructions: "# Instructions\nexact text",
  voiceCallInstructions: "You are the voice of Resident.",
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
const block = () => root.querySelector("pre[aria-label='Instructions preview']");
const click = async (el: HTMLElement) => {
  await act(() => el.click());
  await flush();
};

test("unchanged settings show the view's exact block, prewarm honestly and no daemon call", async () => {
  info.value = { slack_enabled: true, capabilities: [] } as never;
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view()} settings={base()} onChange={onChange} disabled={false} />);
  expect(block()!.textContent).toBe("# Instructions\nexact text");
  expect(root.textContent).toContain("Unavailable");
  expect(root.textContent).toContain("Nothing is sent to keep the cache");
  expect(root.querySelector("#rf-prewarm")).toBeNull();
  expect(button("Clear allowance")).toBeUndefined();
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
  expect(block()).toBeNull();
  expect(root.textContent).toContain("Updating the preview");
  await flush(300);
  expect(app.ResidentSave).toHaveBeenCalledTimes(1);
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "rev1", settings: draft, preview: true });
  const pre = block()!;
  expect(pre.textContent).toBe("<b>preview</b>");
  expect(pre.querySelector("b")).toBeNull();

  app.ResidentSave.mockImplementation(() => Promise.reject(JSON.stringify({ code: "invalid_request", message: "resident settings: fold must be smaller than the segment", retryable: false })));
  await show(<ResidentFields profileId="default" view={view()} settings={{ ...draft, foldTokens: 99999 }} onChange={() => {}} disabled={false} />);
  await flush(300);
  expect(root.querySelector("[role=alert]")!.textContent).toContain("fold must be smaller");
  expect(block()).toBeNull();
});

test("an empty block says so; disabled fields stay readable; Slack shows only when enabled", async () => {
  info.value = { slack_enabled: false, capabilities: [] } as never;
  const settings = { ...base(), prompt: "Be brief." };
  await show(<ResidentFields profileId="default" view={view({ mode: "off", slackEnabled: true, instructions: "", settings })} settings={settings} onChange={() => {}} disabled />);
  expect(block()).toBeNull();
  expect(root.textContent).toContain("no Instructions block");
  expect(input<HTMLTextAreaElement>("rf-prompt").disabled).toBe(true);
  expect(input<HTMLTextAreaElement>("rf-prompt").value).toBe("Be brief.");
  expect(input<HTMLInputElement>("rf-dm").disabled).toBe(true);
  expect(root.textContent).toContain("9 of 65,536 bytes");
});

test("voice instructions are edited with a byte count and previewed exactly with the transcript as of now", async () => {
  const onChange = vi.fn();
  app.ResidentVoicePreview = vi.fn<Handler>((p) => reply({ input: [{ role: "user", text: "Morning." }, { role: "assistant", text: "Morning. Three things today." }], messages: 2, bytes: 35 }, p as string));
  const voiceBlock = () => root.querySelector("pre[aria-label='Voice instructions preview']")?.textContent;
  await show(<ResidentFields profileId="default" view={view()} settings={base()} onChange={onChange} disabled={false} residentId="res" />);
  expect(voiceBlock()).toBe("You are the voice of Resident.");
  expect(root.textContent).toContain("0 of 8,192 bytes");
  expect(root.textContent).toContain("Applies from the next call");
  expect(root.textContent).toContain("Text already sent to OpenAI cannot be recalled.");
  await type(input<HTMLTextAreaElement>("rf-voice"), "Speak slowly.");
  expect(onChange).toHaveBeenLastCalledWith({ ...base(), voiceInstructions: "Speak slowly." });
  expect(app.ResidentVoicePreview).not.toHaveBeenCalled();

  const draft = { ...base(), voiceInstructions: "Speak slowly." };
  app.ResidentSave.mockImplementation((p, req) => reply({ ...view(), settings: (req as { settings: ResidentSettings }).settings, voiceCallInstructions: "You are the voice of Resident.\n\nSpeak slowly." }, p as string));
  await show(<ResidentFields profileId="default" view={view()} settings={draft} onChange={onChange} disabled={false} residentId="res" />);
  expect(root.textContent).toContain("13 of 8,192 bytes");
  await flush(300);
  expect(app.ResidentSave.mock.calls.at(-1)![1]).toEqual({ revision: "rev1", settings: draft, preview: true });
  expect(voiceBlock()).toBe("You are the voice of Resident.\n\nSpeak slowly.");

  const details = root.querySelector<HTMLDetailsElement>("section[aria-label='Voice calls'] details")!;
  details.open = true;
  await act(() => void details.dispatchEvent(new Event("toggle")));
  await flush();
  expect(app.ResidentVoicePreview).toHaveBeenCalledWith("default", "res");
  expect(details.textContent).toContain("As of now");
  expect(details.textContent).toContain("2 messages, 35 bytes of text");
  expect([...root.querySelectorAll("ol[aria-label='Transcript preview'] li")].map((li) => li.textContent)).toEqual(["You Morning.", "Resident Morning. Three things today."]);
});

const granted = { ...base(), prewarmDailyLimit: 8, prewarmMinutes: 45 };

test("before creation cache maintenance waits for the Resident and offers no control", async () => {
  await show(<ResidentFields profileId="default" view={view({ mode: "absent", epoch: 0, revision: "", prewarm: "available" })} settings={base()} onChange={() => {}} disabled={false} />);
  expect(root.textContent).toContain("once the Resident exists and its model is chosen");
  expect(root.querySelector("#rf-prewarm")).toBeNull();
  expect(root.querySelector("#rf-prewarmDailyLimit")).toBeNull();
});

test("an available route explains billing and fills the suggestion only on explicit opt-in", async () => {
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view({ prewarm: "available" })} settings={base()} onChange={onChange} disabled={false} />);
  const text = root.textContent!;
  for (const s of ["generates no text or tool calls", "use quota for a cache read", "cache write", "Savings are not guaranteed", "Nothing is sent unless you allow it", "Up to 36 a day",
    "Only Opus 5.5 or Opus 5.6 with a stored subscription login", "it never falls back to an API key", "Stead checks the login only when it is about to send"]) {
    expect(text).toContain(s);
  }
  expect(input<HTMLInputElement>("rf-prewarm").checked).toBe(false);
  expect(root.querySelector("#rf-prewarmDailyLimit")).toBeNull();
  expect(onChange).not.toHaveBeenCalled();
  expect(app.ResidentSave).not.toHaveBeenCalled();
  await click(input("rf-prewarm"));
  expect(onChange).toHaveBeenLastCalledWith(granted);
});

test("a granted allowance is edited within its range; limit 0 turns it off and minutes 0 pauses", async () => {
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view({ prewarm: "available", settings: granted })} settings={granted} onChange={onChange} disabled={false} />);
  const limit = input<HTMLInputElement>("rf-prewarmDailyLimit");
  expect([limit.value, limit.max]).toEqual(["8", "36"]);
  await type(limit, "36");
  expect(onChange).toHaveBeenLastCalledWith({ ...granted, prewarmDailyLimit: 36 });
  await type(limit, "0");
  expect(onChange).toHaveBeenLastCalledWith(base());
  await type(input("rf-prewarmMinutes"), "0");
  expect(onChange).toHaveBeenLastCalledWith({ ...granted, prewarmMinutes: 0 });
  await click(input("rf-prewarm"));
  expect(onChange).toHaveBeenLastCalledWith(base());

  const paused = { ...granted, prewarmMinutes: 0 };
  await show(<ResidentFields profileId="default" view={view({ prewarm: "available", settings: paused })} settings={paused} onChange={onChange} disabled={false} />);
  expect(root.querySelector("[role=status]")!.textContent).toContain("Paused: no request is sent. You or the Resident can resume");
  expect(input<HTMLInputElement>("rf-prewarm").checked).toBe(true);
});

test("an unavailable route offers only clearing an existing allowance", async () => {
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view({ prewarm: "retention_required", settings: granted })} settings={granted} onChange={onChange} disabled={false} />);
  expect(root.textContent).toContain("Needs one-hour cache retention");
  expect(root.textContent).toContain("Your earlier allowance of 8 requests a day after 45 idle minutes. It sends nothing while unavailable");
  expect(root.querySelector("#rf-prewarm")).toBeNull();
  expect(root.querySelector("#rf-prewarmDailyLimit")).toBeNull();
  await click(button("Clear allowance")!);
  expect(onChange).toHaveBeenLastCalledWith(base());

  await show(<ResidentFields profileId="default" view={view({ prewarm: "unsupported", settings: granted })} settings={base()} onChange={onChange} disabled={false} />);
  expect(root.textContent).toContain("Unavailable");
  expect(root.textContent).toContain("only for Opus 5.5 or Opus 5.6 with a stored subscription login");
  expect(button("Clear allowance")).toBeUndefined();
  expect(root.textContent).toContain("Save settings to apply");

  await show(<ResidentFields profileId="default" view={view({ prewarm: "unsupported", settings: granted })} settings={granted} onChange={onChange} disabled />);
  expect(button("Clear allowance")!.disabled).toBe(true);
});

test("an unavailable route shows a pending draft grant that is not saved, with a way to clear it", async () => {
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view({ prewarm: "unsupported" })} settings={{ ...granted, prewarmMinutes: 0 }} onChange={onChange} disabled={false} />);
  expect(root.textContent).toContain("This draft holds an allowance of 8 requests a day, paused");
  await click(button("Clear allowance")!);
  expect(onChange).toHaveBeenLastCalledWith(base());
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

const target = () => input<HTMLInputElement>("rf-foldTargetTokens");
const bytesField = () => root.querySelector<HTMLInputElement>("#rf-foldTokens");
const alert = () => root.querySelector(".rf-folds [role=alert]");

test("an earlier Resident keeps target 0 and its byte limit; other edits never opt it in", async () => {
  const onChange = vi.fn();
  await show(<ResidentFields profileId="default" view={view()} settings={base()} onChange={onChange} disabled={false} />);
  expect(target().value).toBe("0");
  expect(bytesField()!.value).toBe("2000");
  expect(root.querySelector(".rf-dormant")).toBeNull();
  await type(input("rf-budgetTokens"), "90000");
  expect(onChange).toHaveBeenLastCalledWith({ ...base(), budgetTokens: 90000 });
  await type(target(), "16001");
  expect(root.textContent).toContain("Enter a whole number from 0 to 16000; 0 stays");
  expect(onChange).toHaveBeenCalledTimes(1);
  await type(target(), "2500");
  expect(onChange).toHaveBeenLastCalledWith({ ...base(), foldTargetTokens: 2500 });
});

test("a target hides the byte limit and keeps its value; 0 shows it again", async () => {
  const onChange = vi.fn();
  const opted = { ...base(), foldTargetTokens: 2000 };
  await show(<ResidentFields profileId="default" view={view()} settings={opted} onChange={onChange} disabled={false} />);
  expect(bytesField()).toBeNull();
  expect(root.querySelector(".rf-dormant")!.textContent).toContain("byte limit of 2,000 bytes is kept but unused");
  expect(alert()).toBeNull();

  await show(<ResidentFields profileId="default" view={view({ settings: opted })} settings={opted} onChange={onChange} disabled={false} />);
  await type(target(), "0");
  expect(onChange).toHaveBeenLastCalledWith(base());
  await show(<ResidentFields profileId="default" view={view({ settings: opted })} settings={base()} onChange={onChange} disabled={false} />);
  expect(bytesField()!.value).toBe("2000");
  expect(alert()).toBeNull();
});

test("a byte limit edit together with a target is refused with the field kept in view; a new Resident may set both", async () => {
  const both = { ...base(), foldTokens: 3000, foldTargetTokens: 2000 };
  await show(<ResidentFields profileId="default" view={view()} settings={both} onChange={() => {}} disabled={false} />);
  expect(bytesField()!.value).toBe("3000");
  expect(alert()!.textContent).toContain("save a target change separately");

  const opted = { ...base(), foldTargetTokens: 2000 };
  await show(<ResidentFields profileId="default" view={view({ settings: opted })} settings={{ ...base(), foldTokens: 3000 }} onChange={() => {}} disabled={false} />);
  expect(alert()).not.toBeNull();

  await show(<ResidentFields profileId="default" view={view()} settings={{ ...base(), foldTokens: 3000 }} onChange={() => {}} disabled={false} />);
  expect(alert()).toBeNull();

  await show(<ResidentFields profileId="default" view={view({ mode: "absent", revision: "", settings: opted })} settings={{ ...both, foldTargetTokens: 0 }} onChange={() => {}} disabled={false} />);
  expect(bytesField()!.value).toBe("3000");
  expect(alert()).toBeNull();
});

test("a target change is previewed by the daemon; an answer for an earlier draft is not shown", async () => {
  const answers: ((v: unknown) => void)[] = [];
  app.ResidentSave.mockImplementation((p, req) => new Promise((done) => answers.push(() => done({ generation: 1, profile_id: p, data: { ...view(), settings: (req as { settings: ResidentSettings }).settings, instructions: `target ${(req as { settings: ResidentSettings }).settings.foldTargetTokens}` } }))));
  await show(<ResidentFields profileId="default" view={view()} settings={{ ...base(), foldTargetTokens: 2000 }} onChange={() => {}} disabled={false} />);
  await flush(300);
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "rev1", settings: { ...base(), foldTargetTokens: 2000 }, preview: true });
  await show(<ResidentFields profileId="default" view={view()} settings={{ ...base(), foldTargetTokens: 3000 }} onChange={() => {}} disabled={false} />);
  answers[0](null);
  await flush();
  expect(block()).toBeNull();
  await flush(300);
  answers[1](null);
  await flush();
  expect(block()!.textContent).toBe("target 3000");
});

test("leaving Heartbeats dismisses confirmation without replacing the job controls", async () => {
  jobs = [job()];
  const page = (visible: boolean) => show(<ResidentHeartbeatControls profileId="default" resident={resident} disabled={false} visible={visible} />);
  await page(true);
  const pause = button("Pause");
  await click(button("Cancel…")!);
  expect(button("Cancel heartbeat")).toBeTruthy();
  await page(false);
  await page(true);
  expect(button("Cancel heartbeat")).toBeUndefined();
  expect(button("Pause")).toBe(pause);
  expect(app.JobControl).not.toHaveBeenCalled();
});
