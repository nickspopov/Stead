// Resident sheet: explicit create with one request id, confirmed mode switches
// without replay, and a settings draft that survives outside changes.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Envelope, Resident, ResidentSettings, ResidentSettingsView } from "../src/bridge/types";
import { resetPicker } from "../src/picker/state";
import { ResidentSheet } from "../src/resident/sheet";
import { activeProfileId, connection, home, profiles, profileStore } from "../src/state/profile";

vi.mock("../src/resident/fields", async (original) => ({
  ...(await original<typeof import("../src/resident/fields")>()),
  ResidentFields: (p: { settings: ResidentSettings; onChange: (s: ResidentSettings) => void; disabled: boolean }) => (
    <>
      <textarea
        class="fields-stub"
        aria-label="Prompt"
        disabled={p.disabled}
        value={p.settings.prompt}
        onInput={(e) => p.onChange({ ...p.settings, prompt: (e.target as HTMLTextAreaElement).value })}
      />
      <input
        type="checkbox"
        class="dm-stub"
        aria-label="Slack DM"
        checked={p.settings.slack.dm}
        onChange={(e) => p.onChange({ ...p.settings, slack: { ...p.settings.slack, dm: (e.target as HTMLInputElement).checked } })}
      />
      <input
        class="bytes-stub"
        aria-label="Fold byte limit"
        value={p.settings.foldTokens}
        onInput={(e) => p.onChange({ ...p.settings, foldTokens: Number((e.target as HTMLInputElement).value) })}
      />
      <input class="budget-stub" value={p.settings.budgetTokens} onInput={(e) => p.onChange({ ...p.settings, budgetTokens: Number((e.target as HTMLInputElement).value) })} />
      <input
        class="tail-stub"
        aria-label="Verbatim tail"
        value={p.settings.tailTokens}
        onInput={(e) => p.onChange({ ...p.settings, tailTokens: Number((e.target as HTMLInputElement).value) })}
      />
      <input
        class="target-stub"
        aria-label="Fold target"
        value={p.settings.foldTargetTokens}
        onInput={(e) => p.onChange({ ...p.settings, foldTargetTokens: Number((e.target as HTMLInputElement).value) })}
      />
      <input
        class="limit-stub"
        aria-label="Daily limit"
        value={p.settings.prewarmDailyLimit}
        onInput={(e) => p.onChange({ ...p.settings, prewarmDailyLimit: Number((e.target as HTMLInputElement).value) })}
      />
    </>
  ),
}));
vi.mock("../src/resident/heartbeat", () => ({ ResidentHeartbeatControls: () => <div class="heartbeat-stub" /> }));

type Handler = (...args: unknown[]) => Promise<unknown>;
const settings: ResidentSettings = {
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
};
const view = (over: Partial<ResidentSettingsView> = {}): ResidentSettingsView => ({
  mode: "on",
  epoch: 1,
  revision: "r1",
  settings,
  units: {},
  applies: "Applies from the next run.",
  instructions: "",
  voiceCallInstructions: "",
  slackEnabled: false,
  prewarm: "unsupported",
  ...over,
});
const models = [
  { provider: "anthropic", id: "opus", name: "Opus", context_window: 200000, input: ["text"], reasoning: true, thinking_levels: ["low", "high"] },
  { provider: "openai-codex", id: "astra", name: "Astra", context_window: 400000, input: ["text"], reasoning: true },
  { provider: "claude-cli", id: "cli", name: "CLI", context_window: 200000, input: ["text"], reasoning: false },
];

let resident: Resident | null;
let settingsView: ResidentSettingsView;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let emit: (e: Envelope) => void;
let root: HTMLElement;
let closed: number;

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const flush = () => act(async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); });
const $ = <T extends Element = HTMLElement>(s: string) => root.querySelector<T>(s);
const button = (label: string) => [...root.querySelectorAll("button")].find((b) => b.textContent?.trim() === label) as HTMLButtonElement | undefined;
const click = async (label: string) => { await act(() => button(label)!.click()); await flush(); };
const mutations = () => ["ResidentCreate", "ResidentMode", "ResidentSave", "ResidentHeartbeat", "SetModel"].flatMap((m) => app[m].mock.calls.map(() => m));

beforeEach(() => {
  resident = { id: "res", mode: "on", epoch: 1 };
  settingsView = view();
  resetPicker();
  window.runtime = { EventsOn: (_name: string, cb: (d: any) => void) => ((emit = cb), () => {}) };
  app = {
    Resident: vi.fn<Handler>(() => reply(resident)),
    ResidentSettings: vi.fn<Handler>(() => reply(settingsView)),
    Model: vi.fn<Handler>(() => reply({ conversation_id: "res", effective: { provider: "anthropic", model: "opus" }, default: { provider: "anthropic", model: "opus" }, applies: "" })),
    Models: vi.fn<Handler>(() => reply({ models }, "")),
    Conversations: vi.fn<Handler>(() => reply({ conversations: [{ id: "res", title: "Resident", origin: "local", writable: true, active: false }] })),
    Snapshot: vi.fn<Handler>((_p, id) => reply({ conversation: { id, title: "Resident", origin: "local", writable: true, active: false }, rows: [] })),
    ResidentCreate: vi.fn<Handler>(),
    ResidentDefaults: vi.fn<Handler>(() => reply(view({ mode: "absent", epoch: 0, revision: "" }))),
    ResidentMode: vi.fn<Handler>(),
    ResidentSave: vi.fn<Handler>(),
    ResidentHeartbeat: vi.fn<Handler>(),
    SetModel: vi.fn<Handler>(),
  };
  window.go = { main: { App: app } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  profiles.value = [];
  activeProfileId.value = "default";
  profileStore("default").conversations.value = [];
  profileStore("default").selected.value = null;
  closed = 0;
  root = document.body.appendChild(document.createElement("div"));
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function mount() {
  await act(() => render(<ResidentSheet profileId="default" onClose={() => closed++} />, root));
  await flush();
  await flush();
}

async function choose(selector: string, value: string) {
  await act(() => {
    const s = $<HTMLSelectElement>(selector)!;
    s.value = value;
    s.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
}

test("opening reads only and offers API-provider models without a preselection", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  await mount();
  expect(mutations()).toEqual([]);
  const options = [...root.querySelectorAll<HTMLOptionElement>("#resident-model option")].map((o) => o.value);
  expect(options).toEqual(["", "anthropic/opus", "openai-codex/astra"]);
  expect(button("Create and turn on")!.disabled).toBe(true);
  // Name and model are the form; the settings wait under More.
  const more = $<HTMLDetailsElement>("details.rs-more")!;
  expect([more.open, !!more.querySelector(".fields-stub"), !!more.querySelector("#resident-model")]).toEqual([false, true, false]);
  expect(root.textContent).toContain("Creating turns the Resident on");
});

test("the agent's own model is chosen first when a Resident may use it, and the owner's choice wins", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  const model = () => $<HTMLSelectElement>("#resident-model")!.value;
  profiles.value = [{ id: "default", name: "Stead", model: "openai-codex/astra" }];
  await mount();
  expect(model()).toBe("openai-codex/astra");
  expect(button("Create and turn on")!.disabled).toBe(false);
  expect(mutations()).toEqual([]);
  await choose("#resident-model", "anthropic/opus");
  expect(model()).toBe("anthropic/opus");

  render(null, root);
  profiles.value = [{ id: "default", name: "Stead", model: "claude-cli/cli" }];
  await mount();
  expect([model(), button("Create and turn on")!.disabled]).toEqual(["", true]);
});

test("create retries an unknown outcome under the same request id, then opens the chat", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  app.ResidentCreate.mockRejectedValueOnce(JSON.stringify({ code: "unavailable", message: "Daemon unreachable.", retryable: true }));
  app.ResidentCreate.mockImplementationOnce(() => reply({ request_id: "x", command_id: "c", type: "resident.create", conversation_id: "res", status: "settled" }));
  await mount();
  await choose("#resident-model", "anthropic/opus");
  await choose("select[aria-label=Thinking]", "high");
  await click("Create and turn on");
  expect($(".error")!.textContent).toContain("same request cannot create twice");
  await click("Create and turn on");
  const calls = app.ResidentCreate.mock.calls;
  expect(calls).toHaveLength(2);
  expect(calls[0][1]).toBe(calls[1][1]);
  expect(calls[1][2]).toEqual({ name: "Resident", provider: "anthropic", model: "opus", thinking: "high", confirm_on: true, settings });
  expect(profileStore("default").selected.value).toBe("res");
  expect(closed).toBe(1);
  expect(app.ResidentMode).not.toHaveBeenCalled();
  expect(app.ResidentHeartbeat).not.toHaveBeenCalled();
});

test("an existing Resident at create shows its settings instead of creating again", async () => {
  const absent = view({ mode: "absent", epoch: 0, revision: "" });
  app.Resident.mockImplementationOnce(() => reply(null));
  app.ResidentSettings.mockImplementationOnce(() => reply(absent));
  app.ResidentCreate.mockRejectedValueOnce(JSON.stringify({ code: "conflict", message: "exists", retryable: false, details: { reason: "resident_exists", resident_id: "res" } }));
  await mount();
  await choose("#resident-model", "openai-codex/astra");
  await click("Create and turn on");
  expect(app.ResidentCreate).toHaveBeenCalledTimes(1);
  expect(button("Turn off…")).toBeDefined();
  expect(closed).toBe(0);
});

test("turning off needs confirmation, names the Slack reset and refetches instead of replaying", async () => {
  settingsView = view({ settings: { ...settings, slack: { dm: true, mentions: false } } });
  app.ResidentMode.mockRejectedValueOnce(JSON.stringify({ code: "unavailable", message: "Connection lost.", retryable: true }));
  await mount();
  await click("Turn off…");
  expect(root.textContent).toContain("A backup of the routing settings is saved");
  expect(root.textContent).toContain("does not restore it automatically");
  await click("Cancel");
  expect(app.ResidentMode).not.toHaveBeenCalled();
  await click("Turn off…");
  resident = { id: "res", mode: "stopping", epoch: 1, finishing: true };
  await click("Turn off");
  expect(app.ResidentMode.mock.calls).toEqual([["default", { id: "res", epoch: 1, mode: "off", confirm: true }]]);
  expect(app.Resident.mock.calls.length).toBe(2);
  expect(root.textContent).toContain("Stopping");
  expect($<HTMLTextAreaElement>(".fields-stub")!.disabled).toBe(true);
  expect(button("Save settings")!.disabled).toBe(true);
});

test("turning on needs confirmation and sends the epoch the owner saw", async () => {
  resident = { id: "res", mode: "off", epoch: 2 };
  app.ResidentMode.mockImplementationOnce(() => reply({ id: "res", mode: "on", epoch: 3 }));
  await mount();
  expect(button("Turn off…")).toBeUndefined();
  await click("Turn on…");
  expect(root.textContent).toContain("starts no run");
  expect(root.textContent).toContain("Enabled heartbeats resume");
  await click("Turn on");
  expect(app.ResidentMode.mock.calls[0][1]).toEqual({ id: "res", epoch: 2, mode: "on", confirm: true });
});

test("a draft survives resident.changed, outside changes show as stale, and save sends the chosen revision", async () => {
  await mount();
  await act(() => {
    const t = $<HTMLTextAreaElement>(".fields-stub")!;
    t.value = "Be brief.";
    t.dispatchEvent(new Event("input", { bubbles: true }));
  });
  settingsView = view({ revision: "r2", settings: { ...settings, autoReply: false } });
  await act(() => emit({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", kind: "resident.changed", conversation_id: "res", payload: { mode: "on", epoch: 1 } } }));
  await flush();
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Be brief.");
  expect(root.textContent).toContain("changed elsewhere");
  expect(button("Save settings")!.disabled).toBe(true);
  await click("Keep my changes");
  app.ResidentSave.mockImplementationOnce(() => reply(view({ revision: "r3", settings: { ...settings, prompt: "Be brief." } })));
  await click("Save settings");
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "r2", settings: { ...settings, autoReply: false, prompt: "Be brief." }, preview: false });
  expect(root.textContent).not.toContain("changed elsewhere");
});

test("a stale save keeps the draft and offers the newest settings", async () => {
  await mount();
  await act(() => {
    const t = $<HTMLTextAreaElement>(".fields-stub")!;
    t.value = "Mine";
    t.dispatchEvent(new Event("input", { bubbles: true }));
  });
  settingsView = view({ revision: "r2", settings: { ...settings, prompt: "Theirs" } });
  app.ResidentSave.mockRejectedValueOnce(JSON.stringify({ code: "conflict", message: "stale revision", retryable: false }));
  await click("Save settings");
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Mine");
  await click("Discard my changes");
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Theirs");
  expect(app.ResidentSave).toHaveBeenCalledTimes(1);
});

test("the model changes only by an explicit apply through model.set", async () => {
  app.SetModel.mockImplementationOnce(() => {
    app.Model.mockImplementation(() => reply({ conversation_id: "res", effective: { provider: "openai-codex", model: "astra", thinking: "high" }, default: { provider: "anthropic", model: "opus" }, applies: "" }));
    return reply({ request_id: "x", command_id: "c", type: "model.set", conversation_id: "res", status: "settled" });
  });
  await mount();
  expect(root.textContent).toContain("anthropic/opus");
  expect(button("Change model")!.disabled).toBe(true);
  await choose("#resident-model", "openai-codex/astra");
  await click("Change model");
  expect(app.SetModel.mock.calls[0].slice(2)).toEqual(["res", "openai-codex", "astra", ""]);
  expect(root.textContent).toContain("openai-codex/astra · high");
});

const changed = (epoch: number, mode: Resident["mode"] = "on") =>
  act(() => emit({ generation: 1, profile_id: "default", event: { seq: epoch, cursor: String(epoch), kind: "resident.changed", conversation_id: "res", payload: { mode, epoch } } }));

async function type(selector: string, value: string) {
  await act(() => {
    const t = $<HTMLTextAreaElement>(selector)!;
    t.value = value;
    t.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

test("keep applies only the owner's edits onto the newest settings, never reset Slack routing", async () => {
  settingsView = view({ settings: { ...settings, slack: { dm: true, mentions: true }, agreement: true } });
  await mount();
  await type(".fields-stub", "Mine");
  resident = { id: "res", mode: "on", epoch: 3 };
  settingsView = view({ epoch: 3, revision: "r3", settings: { ...settings, slack: { dm: false, mentions: false }, agreement: false } });
  await changed(3);
  await flush();
  await click("Keep my changes");
  app.ResidentSave.mockImplementationOnce(() => reply(view({ epoch: 3, revision: "r4" })));
  await click("Save settings");
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({
    revision: "r3",
    settings: { ...settings, slack: { dm: false, mentions: false }, agreement: false, prompt: "Mine" },
    preview: false,
  });
});

test("Slack routing edits from an earlier epoch are dropped on keep and must be made again", async () => {
  await mount();
  await type(".fields-stub", "Mine");
  await act(() => $<HTMLInputElement>(".dm-stub")!.click());
  resident = { id: "res", mode: "on", epoch: 2 };
  settingsView = view({ epoch: 2, revision: "r2" });
  await changed(2);
  await flush();
  await click("Keep my changes");
  expect($<HTMLInputElement>(".dm-stub")!.checked).toBe(false);
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Mine");
  expect(root.textContent).toContain("they were dropped");
});

test("Slack routing edits survive keep within the same epoch", async () => {
  await mount();
  await act(() => $<HTMLInputElement>(".dm-stub")!.click());
  settingsView = view({ revision: "r2", settings: { ...settings, prompt: "Theirs" } });
  await changed(1);
  await flush();
  await click("Keep my changes");
  expect($<HTMLInputElement>(".dm-stub")!.checked).toBe(true);
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Theirs");
});

test("a confirmation is bound to the state the owner saw and drops on a new epoch", async () => {
  await mount();
  await click("Turn off…");
  expect(root.textContent).toContain("A backup of the routing settings is saved");
  resident = { id: "res", mode: "on", epoch: 2 };
  settingsView = view({ epoch: 2, revision: "r2" });
  await changed(2);
  await flush();
  expect(button("Turn off")).toBeUndefined();
  expect(root.textContent).toContain("changed while you were confirming");
  expect(app.ResidentMode).not.toHaveBeenCalled();
  await click("Turn off…");
  app.ResidentMode.mockImplementationOnce(() => reply({ id: "res", mode: "stopping", epoch: 2 }));
  await click("Turn off");
  expect(app.ResidentMode.mock.calls[0][1]).toEqual({ id: "res", epoch: 2, mode: "off", confirm: true });
});

test("create opens the chat when resident.changed arrives before the receipt", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  app.ResidentCreate.mockImplementationOnce(async () => {
    resident = { id: "res", mode: "on", epoch: 1 };
    settingsView = view();
    await changed(1);
    for (let i = 0; i < 10; i++) await new Promise((r) => setTimeout(r, 0));
    expect(root.textContent).toContain("Create Resident");
    return reply({ request_id: "x", command_id: "c", type: "resident.create", conversation_id: "res", status: "settled" });
  });
  await mount();
  await choose("#resident-model", "anthropic/opus");
  expect(root.textContent).toContain("Use profile thinking setting");
  await click("Create and turn on");
  await flush();
  expect(profileStore("default").selected.value).toBe("res");
  expect(closed).toBe(1);
});

test("cache maintenance edits are dropped on keep once the allowance changed elsewhere", async () => {
  const granted = { ...settings, prewarmDailyLimit: 8, prewarmMinutes: 45 };
  settingsView = view({ settings: granted, prewarm: "available" });
  await mount();
  await type(".limit-stub", "12");
  await type(".fields-stub", "Mine");
  settingsView = view({ revision: "r2", settings: { ...granted, prewarmDailyLimit: 0, prewarmMinutes: 0 }, prewarm: "available" });
  await changed(1);
  await flush();
  await click("Keep my changes");
  expect($<HTMLInputElement>(".limit-stub")!.value).toBe("0");
  expect(root.textContent).toContain("Cache maintenance changed elsewhere");
  app.ResidentSave.mockImplementationOnce(() => reply(view({ revision: "r3" })));
  await click("Save settings");
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "r2", settings: { ...settings, prompt: "Mine" }, preview: false });
});

test("cache maintenance edits survive keep when only other settings changed", async () => {
  const granted = { ...settings, prewarmDailyLimit: 8, prewarmMinutes: 45 };
  settingsView = view({ settings: granted, prewarm: "available" });
  await mount();
  await type(".limit-stub", "12");
  settingsView = view({ revision: "r2", settings: { ...granted, prompt: "Theirs" }, prewarm: "available" });
  await changed(1);
  await flush();
  await click("Keep my changes");
  expect($<HTMLInputElement>(".limit-stub")!.value).toBe("12");
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Theirs");
  expect(root.textContent).not.toContain("Cache maintenance changed elsewhere");
});

test("a fold target change saves with the byte limit kept; a byte limit edit with a target cannot be saved", async () => {
  await mount();
  await type(".target-stub", "2000");
  expect(button("Save settings")!.disabled).toBe(false);
  await type(".bytes-stub", "3000");
  expect(button("Save settings")!.disabled).toBe(true);
  await type(".bytes-stub", "2000");
  app.ResidentSave.mockImplementationOnce((_p, req) => reply(view({ revision: "r2", settings: (req as { settings: ResidentSettings }).settings })));
  await click("Save settings");
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "r1", settings: { ...settings, foldTargetTokens: 2000 }, preview: false });

  await type(".target-stub", "0");
  await type(".bytes-stub", "3000");
  expect(button("Save settings")!.disabled).toBe(true);
  await type(".bytes-stub", "2000");
  expect(button("Save settings")!.disabled).toBe(false);
});

test("a byte limit edit rebased onto a target set elsewhere cannot be saved; a target edit takes the newest byte limit", async () => {
  await mount();
  await type(".bytes-stub", "3000");
  expect(button("Save settings")!.disabled).toBe(false);
  settingsView = view({ revision: "r2", settings: { ...settings, foldTargetTokens: 2000 } });
  await changed(1);
  await flush();
  await click("Keep my changes");
  expect($<HTMLInputElement>(".bytes-stub")!.value).toBe("3000");
  expect(button("Save settings")!.disabled).toBe(true);
  await type(".bytes-stub", "2000");

  await type(".target-stub", "0");
  settingsView = view({ revision: "r3", settings: { ...settings, foldTargetTokens: 2000, foldTokens: 1500 } });
  await changed(1);
  await flush();
  await click("Keep my changes");
  expect(button("Save settings")!.disabled).toBe(false);
  app.ResidentSave.mockImplementationOnce(() => reply(view({ revision: "r4" })));
  await click("Save settings");
  expect(app.ResidentSave.mock.calls[0][1]).toEqual({ revision: "r3", settings: { ...settings, foldTargetTokens: 0, foldTokens: 1500 }, preview: false });
});

/** fits answers ResidentDefaults calls on demand, in any order. */
function fits() {
  const pending: { model: string; answer: (budget: number) => Promise<void>; fail: (message: string) => Promise<void> }[] = [];
  app.ResidentDefaults.mockImplementation((_p, _provider, model) =>
    new Promise((resolve, reject) => {
      pending.push({
        model: model as string,
        answer: async (budget) => {
          resolve({ generation: 1, profile_id: "default", data: view({ mode: "absent", epoch: 0, revision: "", settings: { ...settings, budgetTokens: budget, tailTokens: budget * 0.4 } }) });
          await flush();
        },
        fail: async (message) => {
          reject(JSON.stringify({ code: "invalid_request", message, retryable: false }));
          await flush();
        },
      });
    }),
  );
  return pending;
}

test("choosing a model fits the untouched sizes to it, keeps the owner's edits and waits for the fit before creating", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  const pending = fits();
  app.ResidentCreate.mockImplementation(() => reply({ request_id: "x", command_id: "c", type: "resident.create", conversation_id: "res", status: "settled" }));
  await mount();
  await type(".fields-stub", "Mine");
  await type(".tail-stub", "50000");
  await choose("#resident-model", "anthropic/opus");
  expect(app.ResidentDefaults.mock.calls).toEqual([["default", "anthropic", "opus"]]);
  expect(button("Create and turn on")!.disabled).toBe(true);
  expect(root.textContent).toContain("Fitting the context sizes");
  await pending[0].answer(150000);
  expect(button("Create and turn on")!.disabled).toBe(false);
  await choose("select[aria-label=Thinking]", "high");
  expect(app.ResidentDefaults).toHaveBeenCalledTimes(1);
  await click("Create and turn on");
  expect(app.ResidentCreate.mock.calls[0][2]).toEqual({
    name: "Resident", provider: "anthropic", model: "opus", thinking: "high", confirm_on: true,
    settings: { ...settings, prompt: "Mine", budgetTokens: 150000, tailTokens: 50000 },
  });
});

test("an answer for an earlier model choice is dropped; a refused fit is shown and leaves the sizes as they were", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  const pending = fits();
  await mount();
  await choose("#resident-model", "anthropic/opus");
  await choose("#resident-model", "openai-codex/astra");
  await pending[1].answer(300000);
  await pending[0].answer(150000);
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("120000");
  expect(button("Create and turn on")!.disabled).toBe(false);

  await type(".tail-stub", "90000");
  await choose("#resident-model", "anthropic/opus");
  await pending[2].fail("the context window of 30000 tokens leaves no room");
  expect($(".error")!.textContent).toContain("leaves no room");
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("90000");
  expect(button("Create and turn on")!.disabled).toBe(true);
  await choose("#resident-model", "openai-codex/astra");
  expect($(".error")).toBeNull();
  await pending[3].answer(250000);
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("90000");
});

test("a new Resident's tail follows its budget until the owner sets it", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  await mount();
  await type(".budget-stub", "400000");
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("160000");
  await type(".tail-stub", "200000");
  await type(".budget-stub", "450000");
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("200000");
});

test("an explicit budget survives a matching intermediate model default", async () => {
  resident = null;
  settingsView = view({ mode: "absent", epoch: 0, revision: "" });
  const pending = fits();
  await mount();
  await type(".budget-stub", "300000");
  await choose("#resident-model", "anthropic/opus");
  await pending[0].answer(300000);
  await choose("#resident-model", "openai-codex/astra");
  await pending[1].answer(150000);
  expect($<HTMLInputElement>(".budget-stub")!.value).toBe("300000");
  expect($<HTMLInputElement>(".tail-stub")!.value).toBe("120000");
});

test("switching settings pages keeps the draft but dismisses a mode confirmation", async () => {
  await mount();
  await type(".fields-stub", "Keep this draft");
  await click("Turn off…");
  expect(button("Turn off")).toBeTruthy();
  await click("Context & cache");
  expect(button("Context & cache")!.getAttribute("aria-current")).toBe("page");
  expect(button("Turn off")).toBeUndefined();
  expect(button("Save settings")!.disabled).toBe(false);
  await click("General");
  expect($<HTMLTextAreaElement>(".fields-stub")!.value).toBe("Keep this draft");
  expect(mutations()).toEqual([]);
});
