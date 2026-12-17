// Cache maintenance in the real Resident sheet and fields: a route change discards a hidden
// unsaved grant, clearing survives, and the allowance inputs tolerate retyping.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Envelope, ResidentSettings, ResidentSettingsView } from "../src/bridge/types";
import { resetPicker } from "../src/picker/state";
import { ResidentSheet } from "../src/resident/sheet";
import { activeProfileId, connection, home, profileStore } from "../src/state/profile";

vi.mock("../src/resident/heartbeat", () => ({ ResidentHeartbeatControls: () => <div /> }));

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
const granted = { ...settings, prewarmDailyLimit: 8, prewarmMinutes: 45 };
const view = (over: Partial<ResidentSettingsView> = {}): ResidentSettingsView => ({
  mode: "on", epoch: 1, revision: "r1", settings, units: {}, applies: "", instructions: "", voiceCallInstructions: "", slackEnabled: false, prewarm: "available", ...over,
});

let settingsView: ResidentSettingsView;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let emit: (e: Envelope) => void;
let root: HTMLElement;
const reply = (data: unknown) => Promise.resolve({ generation: 1, profile_id: "default", data: structuredClone(data) });
const flush = () => act(async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); });
const $ = <T extends Element = HTMLElement>(s: string) => root.querySelector<T>(s);
const button = (label: string) => [...root.querySelectorAll("button")].find((b) => b.textContent?.trim() === label) as HTMLButtonElement | undefined;
const saves = () => app.ResidentSave.mock.calls.map((c) => c[1] as { settings: ResidentSettings; preview: boolean }).filter((r) => !r.preview);
const resync = async () => {
  await act(() => emit({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", kind: "resync", conversation_id: "res", payload: {} } } as Envelope));
  await flush();
};
const type = async (selector: string, value: string) => {
  await act(() => {
    const el = $<HTMLInputElement>(selector)!;
    el.value = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
};

beforeEach(() => {
  settingsView = view();
  resetPicker();
  window.runtime = { EventsOn: (_name: string, cb: (d: any) => void) => ((emit = cb), () => {}) };
  app = {
    Resident: vi.fn<Handler>(() => reply({ id: "res", mode: "on", epoch: 1 })),
    ResidentSettings: vi.fn<Handler>(() => reply(settingsView)),
    Model: vi.fn<Handler>(() => reply({ conversation_id: "res", effective: { provider: "anthropic", model: "opus" }, default: { provider: "anthropic", model: "opus" }, applies: "" })),
    Models: vi.fn<Handler>(() => reply({ models: [] })),
    ResidentSave: vi.fn<Handler>((_p, req) => reply({ ...settingsView, settings: (req as { settings: ResidentSettings }).settings })),
  };
  window.go = { main: { App: app } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  activeProfileId.value = "default";
  profileStore("default").conversations.value = [];
  root = document.body.appendChild(document.createElement("div"));
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function mount() {
  await act(() => render(<ResidentSheet profileId="default" onClose={() => {}} />, root));
  await flush();
  await flush();
}

test("an unsaved grant is discarded when the route stops being available; other edits are saved", async () => {
  await mount();
  await act(() => $<HTMLInputElement>("#rf-prewarm")!.click());
  await flush();
  expect($<HTMLInputElement>("#rf-prewarmDailyLimit")!.value).toBe("8");
  await act(() => {
    const t = $<HTMLTextAreaElement>("#rf-prompt")!;
    t.value = "Mine";
    t.dispatchEvent(new Event("input", { bubbles: true }));
  });
  settingsView = view({ prewarm: "unsupported" });
  await resync();
  expect(root.textContent).toContain("your unsaved change to its allowance was discarded");
  expect(button("Clear allowance")).toBeUndefined();
  await act(() => button("Save settings")!.click());
  await flush();
  expect(saves()).toEqual([{ revision: "r1", settings: { ...settings, prompt: "Mine" }, preview: false }]);
});

test("clearing a saved grant survives the route becoming unavailable", async () => {
  settingsView = view({ settings: granted });
  await mount();
  await act(() => $<HTMLInputElement>("#rf-prewarm")!.click());
  await flush();
  settingsView = view({ settings: granted, prewarm: "retention_required" });
  await resync();
  expect(root.textContent).toContain("cleared in this draft");
  expect(root.textContent).not.toContain("was discarded");
  await act(() => button("Save settings")!.click());
  await flush();
  expect(saves()[0].settings).toEqual(settings);
});

test("a raised grant falls back to the saved one on an unavailable route and stays visible", async () => {
  settingsView = view({ settings: granted });
  await mount();
  await type("#rf-prewarmDailyLimit", "20");
  settingsView = view({ settings: granted, prewarm: "unsupported" });
  await resync();
  expect(root.textContent).toContain("was discarded");
  expect(root.textContent).toContain("Your earlier allowance of 8 requests a day after 45 idle minutes");
  expect(button("Save settings")!.disabled).toBe(true);
});

test("retyping the limit keeps the field: empty and fractional input change nothing until valid", async () => {
  settingsView = view({ settings: granted });
  await mount();
  await type("#rf-prewarmDailyLimit", "");
  expect($<HTMLInputElement>("#rf-prewarm")!.checked).toBe(true);
  expect($<HTMLInputElement>("#rf-prewarmDailyLimit")!.value).toBe("");
  expect(root.textContent).toContain("Enter a whole number from 0 to 36; 8 stays until then");
  expect(button("Save settings")!.disabled).toBe(true);
  await type("#rf-prewarmDailyLimit", "8.5");
  expect(button("Save settings")!.disabled).toBe(true);
  await type("#rf-prewarmDailyLimit", "12");
  expect(root.textContent).not.toContain("Enter a whole number");
  await type("#rf-prewarmMinutes", "");
  await act(() => void $<HTMLInputElement>("#rf-prewarmMinutes")!.dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  await flush();
  expect($<HTMLInputElement>("#rf-prewarmMinutes")!.value).toBe("45");
  await act(() => button("Save settings")!.click());
  await flush();
  expect(saves()[0].settings).toEqual({ ...granted, prewarmDailyLimit: 12 });
  await type("#rf-prewarmDailyLimit", "0");
  expect($("#rf-prewarmDailyLimit")).toBeNull();
  expect($<HTMLInputElement>("#rf-prewarm")!.checked).toBe(false);
});

test("real fields preserve edits across pages and hidden controls stay out of the tab loop", async () => {
  await mount();
  const prompt = $<HTMLTextAreaElement>("#rf-prompt")!;
  await act(() => {
    prompt.value = "Keep drafts";
    prompt.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => button("Communication")!.click());
  expect(prompt.closest("[hidden]")).not.toBeNull();
  expect($("#rf-auto")!.closest("[hidden]")).toBeNull();
  const sheet = $<HTMLElement>(".resident-sheet")!;
  sheet.focus();
  sheet.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true }));
  expect(document.activeElement).toBe(button("Save settings"));
  await act(() => button("General")!.click());
  expect(prompt.closest("[hidden]")).toBeNull();
  expect(prompt.value).toBe("Keep drafts");
  expect(app.ResidentSave).not.toHaveBeenCalled();
});
