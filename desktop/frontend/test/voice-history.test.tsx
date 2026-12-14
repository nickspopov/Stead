// Voice calls in the side panel: turns from frames, the day-grouped list, one call's
// transcript with its requests linked to the chat, copy and local updates.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation } from "../src/bridge/types";
import { SidePanel } from "../src/panel";
import { openPanel, panelStack } from "../src/panel/state";
import { activeProfileId, connection, home, profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, load, transcript } from "../src/state/transcript";
import { entries, savedFrames, type VoiceCall, type VoiceFrame } from "../src/voice/history";

const id = "c0ffee00000000000000000000000002";
const conv: Conversation = { id, title: "Trip plan", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false };
const f = (speaker: VoiceFrame["speaker"], start_ms: number, end_ms: number, text: string): VoiceFrame =>
  speaker === "delegation" ? { speaker, start_ms, end_ms, request_id: text } : { speaker, start_ms, end_ms, text };

type Handler = (...args: unknown[]) => Promise<unknown>;
let pages: Record<number, { calls: VoiceCall[]; next: number }>;
let history: ReturnType<typeof vi.fn<Handler>>;
let root: HTMLElement;

configureTranscriptAPI(() => ({
  snapshot: async () => ({
    version: "1",
    conversation: conv,
    queue: { pending: 0, steer_pending: 0 },
    has_more: false,
    runs: [],
    rows: [{ id: 41, kind: "user", text: { text: "Book a table", bytes: 12 }, source: { kind: "owner", request_id: "req-1" } }],
  }),
  before: () => new Promise(() => {}),
  after: () => new Promise(() => {}),
}));

beforeEach(() => {
  history = vi.fn<Handler>(async (_p, _c, cursor) => ({ generation: 1, profile_id: "work", data: structuredClone(pages[cursor as number]) }));
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: { VoiceHistory: history } as unknown as Record<string, Handler> } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  profiles.value = [{ id: "work", name: "Ada" }];
  activeProfileId.value = "work";
  profileStore("work").conversations.value = [conv];
  panelStack.value = [];
  root = document.createElement("div");
  document.body.append(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  panelStack.value = [];
});

async function flush() {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
const $$ = (sel: string) => [...root.querySelectorAll<HTMLElement>(sel)];
const button = (name: string) => $$("button").find((b) => (b.getAttribute("aria-label") ?? b.textContent?.trim()) === name);

test("entries joins one speaker's fragments, also across a short backchannel, and keeps requests in order", () => {
  const list = entries([
    f("owner", 2000, 3000, " a table"),
    f("owner", 0, 1000, "Please"),
    f("owner", 1000, 2000, " book"),
    f("assistant", 1500, 1800, "Mm-hm."),
    f("delegation", 3100, 3100, "req-1"),
    f("assistant", 3500, 9000, "Sure, I asked the agent."),
    f("owner", 9500, 9800, "Thanks."),
    f("assistant", 20_000, 20_100, " "),
  ]);
  expect(list).toEqual([
    { kind: "turn", speaker: "owner", start: 0, end: 3000, text: "Please book a table" },
    { kind: "turn", speaker: "assistant", start: 1500, end: 1800, text: "Mm-hm." },
    { kind: "request", start: 3100, requestID: "req-1" },
    { kind: "turn", speaker: "assistant", start: 3500, end: 9000, text: "Sure, I asked the agent." },
    { kind: "turn", speaker: "owner", start: 9500, end: 9800, text: "Thanks." },
  ]);
  // A long turn of the other side, or a long pause around a short one, starts a new turn.
  expect(entries([f("owner", 0, 1000, "One."), f("assistant", 1000, 4000, "Long answer."), f("owner", 4100, 5000, "Two.")]).length).toBe(3);
  expect(entries([f("owner", 0, 1000, "One."), f("assistant", 1000, 1500, "Ok."), f("owner", 4000, 5000, "Two.")]).length).toBe(3);
});

test("the calls list groups by day with time, duration and excerpt; a call opens as timestamped turns", async () => {
  const now = new Date();
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 5).toISOString();
  const older = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 9, 30).toISOString();
  pages = {
    0: { calls: [{ id: "call-2", started_at: today, frames: [f("assistant", 0, 900, "Hi."), f("owner", 1000, 65_000, "Plan the trip"), f("delegation", 65_100, 65_100, "req-1")] }], next: 7 },
    7: { calls: [{ id: "call-1", started_at: older, text: "You: legacy line\nAssistant: kept as is" }], next: 0 },
  };
  void load(transcript("work", id));
  act(() => {
    openPanel({ kind: "voice", conversationId: id });
    render(<SidePanel overlay={false} />, root);
  });
  await flush();
  expect($$(".sec-h b").map((b) => b.textContent)).toEqual(["Today"]);
  expect($$(".vcall")[0].textContent).toContain("00:05");
  expect($$(".vcall")[0].textContent).toContain("1:05");
  expect($$(".vcall-text")[0].textContent).toBe("Plan the trip");
  act(() => button("Older calls")!.click());
  await flush();
  expect(history).toHaveBeenLastCalledWith("work", id, 7);
  expect($$(".sec-h b").map((b) => b.textContent)).toEqual(["Today", "Yesterday"]);
  expect(button("Older calls")).toBeUndefined();

  act(() => $$(".vcall")[1].click());
  expect($$(".vlegacy")[0].textContent).toBe("You: legacy line\nAssistant: kept as is");
  act(() => button("Back")!.click());
  act(() => $$(".vcall")[0].click());
  expect(panelStack.value.at(-1)).toEqual({ kind: "voice", conversationId: id, callId: "call-2" });
  const turns = $$(".vturn");
  expect(turns.map((t) => t.querySelector("b")!.textContent)).toEqual(["Ada", "You"]);
  expect(turns.map((t) => t.querySelector(".time")!.textContent)).toEqual(["0:00", "0:01"]);
  expect($$(".vreq")[0].textContent).toContain("Request sent to chat");
  expect(button("Show in chat")).toBeDefined();

  const writeText = vi.fn(() => Promise.resolve());
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  act(() => button("Copy transcript")!.click());
  expect(writeText).toHaveBeenCalledWith("[0:00] Ada: Hi.\n[0:01] You: Plan the trip\n[1:05] Request sent to chat");
});

test("savedFrames updates the open call without a read, skips frames a read brought and survives a stale read", async () => {
  const fresh = "c0ffee00000000000000000000000003";
  const started = Date.now();
  pages = { 0: { calls: [{ id: "call-3", started_at: new Date(started).toISOString(), frames: [f("owner", 0, 500, "Hello")] }], next: 0 } };
  act(() => {
    openPanel({ kind: "voice", conversationId: fresh, callId: "call-3" });
    render(<SidePanel overlay={false} />, root);
  });
  await flush();
  expect(history).toHaveBeenCalledTimes(1);
  act(() => savedFrames("work", fresh, "call-3", started, [f("owner", 0, 500, "Hello")], 1));
  act(() => savedFrames("work", fresh, "call-3", started, [f("owner", 500, 900, " there"), f("assistant", 1000, 1500, "Hi!")], 3));
  expect($$(".vturn-text").map((t) => t.textContent)).toEqual(["Hello there", "Hi!"]);
  act(() => savedFrames("work", fresh, "call-4", started + 60_000, [f("owner", 0, 400, "New call")], 1));
  act(() => savedFrames("work", "other", "call-5", started, [f("owner", 0, 400, "Elsewhere")], 1));
  expect(history).toHaveBeenCalledTimes(1);

  act(() => void (panelStack.value = [{ kind: "voice", conversationId: fresh }]));
  await flush();
  // The reread page lacks call-4 and has fewer frames of call-3: the local frames stay.
  expect(history).toHaveBeenCalledTimes(2);
  expect($$(".vcall-text").map((t) => t.textContent)).toEqual(["New call", "Hello there"]);
});
