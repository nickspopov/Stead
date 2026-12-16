// Voice controls beside Send and the floating voice panel, against a mocked controller.
import { signal } from "@preact/signals";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { profileStore } from "../src/state/profile";
import type { VoiceState } from "../src/voice/controller";

const ctl = vi.hoisted(() => ({ startVoice: vi.fn(), toggleMute: vi.fn(), endVoice: vi.fn() }));
vi.mock("../src/voice/controller", () => ({ voice: signal(null), startVoice: ctl.startVoice, toggleMute: ctl.toggleMute, endVoice: ctl.endVoice }));

const { voice } = await import("../src/voice/controller");
const { VoiceControls, VoicePanel, minimized } = await import("../src/voice/panel");
const { clock } = await import("../src/voice/history");
const { panelStack } = await import("../src/panel/state");

const conv: Conversation = { id: "c1", title: "Trip plan", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false };
const state = (over: Partial<VoiceState> = {}): VoiceState => ({ title: "Trip plan", conversationID: "c1", started: Date.now(), phase: "listening", error: "", muted: false, level: 0.5, tasks: [], ...over });

let root: HTMLElement;
beforeEach(() => {
  vi.useFakeTimers();
  root = document.createElement("div");
  document.body.append(root);
  voice.value = null;
  minimized.value = false;
  vi.clearAllMocks();
});
afterEach(() => {
  render(null, root);
  root.remove();
  vi.runAllTimers();
  vi.useRealTimers();
});

const $ = (sel: string) => root.querySelector<HTMLElement>(sel);
const button = (name: string) => [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent?.trim()) === name);

test("controls show in any profile's writable local root conversations", () => {
  const cases: [string, Partial<Conversation>, boolean][] = [
    ["default", {}, true],
    ["work", {}, true],
    ["default", { origin: "slack" }, false],
    ["default", { origin: "child", parent_id: "c0" }, false],
    ["default", { writable: false }, false],
    ["default", { resident: { mode: "on", epoch: 3, local_reply: { message_id: 0, action_seq: 0 } } }, true],
    ["default", { resident: { mode: "stopping", epoch: 3, local_reply: { message_id: 0, action_seq: 0 } } }, false],
    ["default", { resident: { mode: "off", epoch: 3, local_reply: { message_id: 0, action_seq: 0 } } }, false],
  ];
  for (const [profile, over, shown] of cases) {
    act(() => render(<VoiceControls store={profileStore(profile)} conversation={{ ...conv, ...over }} />, root));
    expect(!!button("Voice"), `${profile} ${JSON.stringify(over)}`).toBe(shown);
  }
});

test("Voice starts a session for this conversation, reopens it here and is disabled while another runs", () => {
  const store = profileStore("default");
  act(() => render(<VoiceControls store={store} conversation={conv} />, root));
  act(() => button("Voice")!.click());
  expect(ctl.startVoice).toHaveBeenCalledWith("default", "c1", "Trip plan", 0);

  act(() => {
    voice.value = state();
    minimized.value = true;
  });
  expect(button("Voice")!.getAttribute("aria-pressed")).toBe("true");
  act(() => button("Voice")!.click());
  expect(minimized.value).toBe(false);
  expect(ctl.startVoice).toHaveBeenCalledTimes(1);

  act(() => {
    voice.value = state({ conversationID: "c2", title: "Other" });
  });
  expect(button("Voice")!.disabled).toBe(true);
});

test("a Resident call is bound to the epoch on screen", () => {
  const resident = { ...conv, resident: { mode: "on" as const, epoch: 7, local_reply: { message_id: 0, action_seq: 0 } } };
  act(() => render(<VoiceControls store={profileStore("default")} conversation={resident} />, root));
  act(() => button("Voice")!.click());
  expect(ctl.startVoice).toHaveBeenCalledWith("default", "c1", "Trip plan", 7);
});

test("Voice calls toggles this conversation's calls in the side panel", () => {
  panelStack.value = [];
  act(() => render(<VoiceControls store={profileStore("work")} conversation={conv} />, root));
  act(() => button("Voice calls")!.click());
  expect(panelStack.value).toEqual([{ kind: "voice", conversationId: "c1" }]);
  expect(button("Voice calls")!.getAttribute("aria-pressed")).toBe("true");
  act(() => button("Voice calls")!.click());
  expect(panelStack.value).toEqual([]);
});

test("the panel shows phase, timer, level, tasks, error and disclosure, pinned to its conversation", () => {
  act(() => render(<VoicePanel />, root));
  expect(root.innerHTML).toBe("");
  act(() => {
    voice.value = state({ tasks: [{ id: "t1", text: "Book a table", status: "running" }] });
  });
  expect($(".voice-phase")!.textContent).toBe("Listening");
  expect($(".voice-title")!.textContent).toBe("Trip plan");
  expect($(".voice-time")!.textContent).toBe("0:00");
  act(() => void vi.advanceTimersByTime(65_000));
  expect($(".voice-time")!.textContent).toBe("1:05");
  expect($(".voice-stage .voice-orb")!.style.getPropertyValue("--level")).toBe("0.5");
  expect($(".voice-tasks")!.textContent).toContain("Book a table");
  expect($(".voice-note")!.textContent).toMatch(/OpenAI.*recent messages|recent messages.*OpenAI/);
  expect($(".voice-note")!.textContent).toContain("transcript is saved");

  profileStore("default").selected.value = "c9";
  expect($(".voice-title")!.textContent).toBe("Trip plan");

  act(() => {
    voice.value = state({ phase: "speaking", muted: true });
  });
  expect($(".voice-orb")!.dataset.phase).toBe("speaking");
  expect($(".voice-stage .voice-orb")!.style.getPropertyValue("--level")).toBe("0");
  act(() => {
    voice.value = state({ phase: "error", error: "Microphone unavailable" });
  });
  expect(root.querySelector("[role=alert]")!.textContent).toBe("Microphone unavailable");
});

test("mute and end call the controller; minimize goes to a chip and back by keyboard", () => {
  voice.value = state();
  act(() => render(<VoicePanel />, root));
  act(() => button("Mute")!.click());
  expect(ctl.toggleMute).toHaveBeenCalledTimes(1);
  act(() => button("End")!.click());
  expect(ctl.endVoice).toHaveBeenCalledTimes(1);

  act(() => void $(".voice-panel")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  expect($(".voice-panel")).toBeNull();
  const open = $(".voice-chip-open")!;
  expect(open.tagName).toBe("BUTTON");
  expect(open.getAttribute("aria-label")).toBe("Show voice · Trip plan · Listening");
  act(() => button("End voice")!.click());
  expect(ctl.endVoice).toHaveBeenCalledTimes(2);
  act(() => open.click());
  expect($(".voice-panel")).not.toBeNull();
  act(() => button("Minimize")!.click());
  expect(minimized.value).toBe(true);
});

test("clock formats minutes and hours", () => {
  expect(clock(0)).toBe("0:00");
  expect(clock(599_999)).toBe("9:59");
  expect(clock(3_725_000)).toBe("1:02:05");
});
