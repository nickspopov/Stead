// Voice settings: the per-agent voice chooser with its paid preview, and the
// host key control of desktop Settings, against mocked bindings and LiveMedia.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import { SettingsSheet } from "../src/shell/sheets";
import { slots } from "../src/shell/slots";
import { connection, home, profileStore } from "../src/state/profile";
import type { VoiceState } from "../src/voice/controller";

const media = vi.hoisted(() => ({ made: [] as { callbacks: any; options: any; start: any; close: any }[] }));
vi.mock("../src/voice/media", () => ({
  LiveMedia: class {
    start = vi.fn(() => Promise.resolve());
    close = vi.fn();
    constructor(public callbacks: any, public options: any) {
      media.made.push(this as any);
    }
  },
}));

const { voice } = await import("../src/voice/controller");
const { preview, PREVIEW_LIMIT_MS } = await import("../src/voice/preview");
const { VoiceSection } = await import("../src/voice/settings");

type Handler = (...args: unknown[]) => Promise<unknown>;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data });
const settings = (over = {}) => ({ configured: true, voice: "marin", voices: ["marin", "cedar"], ...over });
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;

beforeEach(() => {
  app = {
    VoiceSettings: vi.fn<Handler>((p) => reply(settings(), p as string)),
    SetVoice: vi.fn<Handler>((p, v) => reply(settings({ voice: v }), p as string)),
    PreviewVoice: vi.fn<Handler>((p) => reply("answer-sdp", p as string)),
    SetVoiceKey: vi.fn<Handler>((p) => reply(true, p as string)),
    RemoveVoiceKey: vi.fn<Handler>((p) => reply(false, p as string)),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  media.made.length = 0;
  voice.value = null;
  preview.value = null;
  delete slots.connection;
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
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

const button = (text: string) => Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent?.includes(text))!;
const show = async (node: preact.ComponentChild) => {
  await act(() => render(node, root));
  await flush();
};

test("the chooser lists voices, saves the choice per profile and discloses the paid preview", async () => {
  await show(<VoiceSection store={profileStore("work")} />);
  const select = root.querySelector<HTMLSelectElement>("#voice-choice")!;
  expect(Array.from(select.options, (o) => o.value)).toEqual(["marin", "cedar"]);
  expect(root.textContent).toContain("billed to this host's key");
  expect(root.textContent).toContain("microphone is not used");
  select.value = "cedar";
  await act(() => { select.dispatchEvent(new Event("change")); });
  await flush();
  expect(app.SetVoice).toHaveBeenCalledWith("work", "cedar");
  expect(select.value).toBe("cedar");
});

test("preview starts a microphone-free session for the chosen voice, stops on Stop, the time limit and unmount", async () => {
  vi.useFakeTimers();
  await show(<VoiceSection store={profileStore("default")} />);
  await act(() => button("Preview").click());
  await flush();
  expect(media.made).toHaveLength(1);
  expect(media.made[0].options).toEqual({ preview: true });
  await expect(media.made[0].callbacks.exchange("offer")).resolves.toBe("answer-sdp");
  expect(app.PreviewVoice).toHaveBeenCalledWith("default", "marin", "offer");
  expect(button("Stop").getAttribute("aria-pressed")).toBe("true");
  await act(() => button("Stop").click());
  expect(media.made[0].close).toHaveBeenCalled();
  expect(preview.value).toBeNull();

  await act(() => button("Preview").click());
  await flush();
  await act(() => { vi.advanceTimersByTime(PREVIEW_LIMIT_MS); });
  expect(media.made[1].close).toHaveBeenCalled();
  expect(root.textContent).toContain("Preview");

  await act(() => button("Preview").click());
  await flush();
  await act(() => render(null, root));
  expect(media.made[2].close).toHaveBeenCalled();
  expect(preview.value).toBeNull();
});

test("a failed preview shows a fixed message, never the raw error", async () => {
  await show(<VoiceSection store={profileStore("default")} />);
  await act(() => button("Preview").click());
  await flush();
  await act(() => media.made[0].callbacks.failed("upstream 401 sk-secret"));
  expect(root.textContent).toContain("The preview could not play.");
  expect(root.textContent).not.toContain("sk-secret");
});

test("preview is unavailable during a call and without a key", async () => {
  voice.value = { phase: "listening" } as VoiceState;
  await show(<VoiceSection store={profileStore("default")} />);
  expect(button("Preview").disabled).toBe(true);
  voice.value = null;
  app.VoiceSettings.mockImplementation((p) => reply(settings({ configured: false }), p as string));
  await show(<VoiceSection store={profileStore("other")} />);
  expect(button("Preview").disabled).toBe(true);
  expect(root.textContent).toContain("add an OpenAI key in Settings");
});

test("desktop Settings adds a key from a cleared password field and removes it only after confirmation", async () => {
  app.VoiceSettings.mockImplementation((p) => reply(settings({ configured: false }), p as string));
  await show(<SettingsSheet />);
  expect(root.textContent).toContain("not set");
  await act(() => button("Add key").click());
  const input = root.querySelector<HTMLInputElement>('input[type="password"]')!;
  expect(input.autocomplete).toBe("off");
  input.value = "sk-test";
  await act(() => { input.dispatchEvent(new Event("input")); });
  await act(() => input.form!.requestSubmit());
  await flush();
  expect(app.SetVoiceKey).toHaveBeenCalledWith("default", "sk-test");
  expect(root.querySelector('input[type="password"]')).toBeNull();
  expect(root.innerHTML).not.toContain("sk-test");
  expect(button("Replace key")).toBeTruthy();

  await act(() => button("Remove…").click());
  expect(app.RemoveVoiceKey).not.toHaveBeenCalled();
  await act(() => button("Remove key").click());
  await flush();
  expect(app.RemoveVoiceKey).toHaveBeenCalledWith("default");
  expect(root.textContent).toContain("not set");
});

test("a failed key save clears the field and hides the raw error", async () => {
  app.SetVoiceKey.mockImplementation(() => Promise.reject(JSON.stringify({ code: "internal", message: "keychain: sk-bad rejected", retryable: false })));
  await show(<SettingsSheet />);
  await act(() => button("Replace key").click());
  const input = root.querySelector<HTMLInputElement>('input[type="password"]')!;
  input.value = "sk-bad";
  await act(() => { input.dispatchEvent(new Event("input")); });
  await act(() => input.form!.requestSubmit());
  await flush();
  expect(root.textContent).toContain("Could not save the key.");
  expect(root.querySelector<HTMLInputElement>('input[type="password"]')!.value).toBe("");
  expect(root.innerHTML).not.toContain("sk-bad");
});

test("the web page has the chooser but no key control", async () => {
  slots.connection = () => null;
  await show(<SettingsSheet />);
  expect(root.textContent).not.toContain("OpenAI key");
  expect(app.VoiceSettings).not.toHaveBeenCalled();
  await show(<VoiceSection store={profileStore("default")} />);
  expect(root.querySelector("#voice-choice")).not.toBeNull();
});
