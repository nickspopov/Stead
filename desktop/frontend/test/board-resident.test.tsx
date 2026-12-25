// The Resident inspection tab of the Board page: shown only for an existing
// Resident, read on selection and visibility, paged per list, links into the chat.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

const opened = vi.hoisted(() => [] as [string, number][]);
vi.mock("../src/palette/palette", () => ({ openMessage: (c: string, m: number) => opened.push([c, m]) }));

import { GlobalBoardPage } from "../src/board/index";
import { selectedBoard } from "../src/board/state";
import { adopt } from "../src/bridge/events";
import type { Envelope, Info, ResidentInspection, ResidentInspectionRun, ResidentSpan } from "../src/bridge/types";
import { residentBoardScope } from "../src/resident/open";
import { info } from "../src/shell/data";
import { connection, home, profileStore } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let listeners: ((e: Envelope) => void)[] = [];
let generationNo = 500;
let hidden = false;
let resident: { id: string; mode: string; epoch: number } | null;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: generationNo, profile_id: profile, data: structuredClone(data) });

const run = (n: number): ResidentInspectionRun => ({
  run_id: `r${n}`,
  status: "completed",
  reply: "auto",
  started_at: "2026-12-15T10:00:00Z",
  finished_at: "2026-12-15T10:00:05Z",
  inputs: [{ message_id: n * 10, at: null, kind: "owner", audience: "local", outcome: "replied" }],
  final: { message_id: n * 10 + 1, empty: false, target_message_id: n * 10, audience: "local" },
  actions: [],
  model_calls: 2,
  tool_calls: 1,
  failed_calls: 0,
  model_ns: 2e9,
  tool_ns: 1e8,
  usage: { input: 1200, output: 80, reported_calls: 2, cache_reported_calls: 0 },
});

const overview = (): ResidentInspection => ({
  resident_id: "res1",
  lifecycle: { mode: "off", epoch: 3, on_since: null, finishing: false },
  activity: { last_run: null, last_input: null, last_action: null },
  context: null,
  maintenance: {
    prewarm: "unsupported",
    prewarm_usage: { day: "2026-12-15", attempts: 0, hits: 0, errors: 0, cancelled: 0, unknown_usage: 0, input: 0, cache_read: 0, cache_write: 0, output: 0, last_at: null, last_outcome: "" },
    prewarm_next: null,
    prewarm_limit: 0,
    prewarm_reason: "",
    fold_usage: [],
  },
  runs: { items: [run(9)], has_more: true, next_before: 40 },
  folds: { items: [{ id: 7, level: 1, from: { message_id: 3, at: null }, through: { message_id: 5, at: null }, text_bytes: 900, model: "p/m", created_at: null, accepted: true }], has_more: true, next_before: 7 },
});

beforeEach(() => {
  generationNo += 1;
  hidden = false;
  opened.length = 0;
  resident = { id: "res1", mode: "off", epoch: 3 };
  listeners = [];
  app = {
    Boards: vi.fn<Handler>(() => reply([])),
    Board: vi.fn<Handler>(() => reply({ scope: "global", title: "", revision: 0 })),
    Resident: vi.fn<Handler>(() => reply(resident)),
    ResidentInspection: vi.fn<Handler>((_p, runs, folds) => {
      if (runs) return reply({ resident_id: "res1", runs: { items: [run(1)], has_more: false } });
      if (folds) return reply({ resident_id: "res1", folds: { items: [], has_more: false } });
      return reply(overview());
    }),
  };
  window.runtime = { EventsOn: (_: string, f: (e: Envelope) => void) => (listeners.push(f), () => (listeners = listeners.filter((l) => l !== f))) };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (hidden ? "hidden" : "visible") });
  adopt(generationNo);
  home.value = { home: "/tmp/home", generation: generationNo, connection: "connected" };
  connection.value = "connected";
  info.value = { capabilities: ["resident.inspection"] } as unknown as Info;
  selectedBoard.value = {};
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  info.value = null;
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

async function mount() {
  await act(async () => render(<GlobalBoardPage store={profileStore("default")} />, root));
  await flush();
}

const tab = () => root.querySelector<HTMLButtonElement>(`button[data-scope="${residentBoardScope}"]`);
const button = (text: string) => [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text)!;
const inspections = () => app.ResidentInspection.mock.calls.map((c) => c.slice(1));
async function click(el: HTMLElement) {
  await act(async () => el.click());
  await flush();
}

test("the tab exists only for a profile with a Resident and a daemon that serves inspection", async () => {
  resident = null;
  await mount();
  expect(tab()).toBeNull();
  render(null, root);
  resident = { id: "res1", mode: "on", epoch: 1 };
  info.value = { capabilities: [] } as unknown as Info;
  await mount();
  expect(tab()).toBeNull();
  expect(app.Resident).toHaveBeenCalledTimes(1);
  render(null, root);
  info.value = { capabilities: ["resident.inspection"] } as unknown as Info;
  await mount();
  expect(tab()?.textContent).toBe("Resident");
  expect(app.ResidentInspection).not.toHaveBeenCalled();
});

test("selecting reads the overview once, refresh and reconnect read again, a hidden page does not read", async () => {
  await mount();
  await click(tab()!);
  expect(inspections()).toEqual([[0, 0]]);
  expect(root.querySelector(".resident-inspection")?.textContent).toContain("No accepted request yet.");
  expect(root.querySelector("iframe")).toBeNull();
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh"]')!);
  expect(inspections()).toHaveLength(2);
  hidden = true;
  await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
  await act(async () => listeners.forEach((l) => l({ generation: generationNo, state: "connected" })));
  await flush();
  expect(inspections()).toHaveLength(2);
  hidden = false;
  await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
  await flush();
  expect(inspections()).toHaveLength(3);
  await act(async () => listeners.forEach((l) => l({ generation: generationNo, profile_id: "default", event: { kind: "resident.changed", conversation_id: "res1" } as Envelope["event"] })));
  await flush();
  expect(inspections()).toHaveLength(4);
  const accepted = (conversation_id: string) =>
    act(async () => listeners.forEach((l) => l({ generation: generationNo, profile_id: "default", event: { kind: "message.appended", conversation_id, payload: { role: "assistant", id: 5 } } as Envelope["event"] })));
  await accepted("other");
  await flush();
  expect(inspections()).toHaveLength(4);
  await accepted("res1");
  await flush();
  expect(inspections()).toHaveLength(5);
});

test("journal and folds page independently with back, and message links open the Resident chat", async () => {
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  await click(button("Journal"));
  expect(root.querySelector("[data-run=r9]")).not.toBeNull();
  await click(button("#90"));
  expect(opened).toEqual([["res1", 90]]);
  await click(button("Older"));
  expect(inspections().at(-1)).toEqual([40, 0]);
  expect(root.querySelector("[data-run=r1]")).not.toBeNull();
  expect(button("Older").disabled).toBe(true);
  await click(button("Folds"));
  expect(root.querySelector("[data-fold='7']")?.textContent).toContain("Accepted");
  await click(button("Older"));
  expect(inspections().at(-1)).toEqual([0, 7]);
  expect(root.textContent).toContain("No folds yet.");
  await click(button("Journal"));
  expect(root.querySelector("[data-run=r1]")).not.toBeNull();
  const calls = inspections().length;
  await click(button("Newer"));
  expect(root.querySelector("[data-run=r9]")).not.toBeNull();
  expect(inspections()).toHaveLength(calls);
});

test("context with a fold between verbatim messages names the stretches and the newest fold end, not a boundary", async () => {
  const budget = { context_tokens: 200_000, reserved_output_tokens: 32_000, safety_tokens: 8_000, input_limit: 160_000, estimated_input_tokens: 90_000, estimate_basis: "usage" as const, byte_input_tokens: 0, media_tokens: 0 };
  const spans: ResidentSpan[] = [
    { kind: "messages", from_id: 1, through_id: 4, messages: 4 },
    { kind: "fold", from_id: 5, through_id: 20, fold_id: 7, level: 1 },
    { kind: "messages", from_id: 21, through_id: 30, messages: 10 },
  ];
  app.ResidentInspection.mockImplementationOnce(() =>
    reply({ ...overview(), context: { built_at: null, memory_sha: "", prompt_version: "1", history_count: 14, history_first_id: 1, history_last_id: 30, folded_through: { message_id: 20, at: null }, folds: [{ level: 1, count: 1 }], spans, owner_at: null, turn_at: null, budget } }),
  );
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  const fact = (key: string) => [...root.querySelectorAll("dt")].find((d) => d.textContent === key)?.nextElementSibling?.textContent;
  expect(fact("History")).toBe("14 messages in 2 stretches · #1 to #30");
  expect(fact("Newest fold ends")).toContain("#20");
  expect(fact("Folded to")).toBeUndefined();
  expect(fact("Input")).toContain("estimate from usage");
});

test("a reported Resident prompt is not marked as an estimate", async () => {
  const budget = { context_tokens: 200_000, reserved_output_tokens: 32_000, safety_tokens: 8_000, input_limit: 160_000, estimated_input_tokens: 90_000, estimate_basis: "reported" as const, byte_input_tokens: 0, media_tokens: 0 };
  app.ResidentInspection.mockImplementationOnce(() =>
    reply({ ...overview(), context: { built_at: null, memory_sha: "", prompt_version: "1", history_count: 0, history_first_id: 0, history_last_id: 0, folded_through: null, folds: [], spans: [], owner_at: null, turn_at: null, budget } }),
  );
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  const input = [...root.querySelectorAll("dt")].find((d) => d.textContent === "Input")?.nextElementSibling?.textContent;
  expect(input).toContain("reported by the provider");
  expect(input).not.toContain("estimate");
});

test("a reply for another profile is dropped and a vanished Resident removes the tab", async () => {
  app.ResidentInspection.mockImplementationOnce(() => reply(overview(), "other"));
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  expect(root.querySelector(".resident-inspection")?.textContent).toContain("Loading");
  expect(root.textContent).not.toContain("res1");
  resident = null;
  app.ResidentInspection.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "not_found", message: "no Resident", retryable: false })));
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh"]')!);
  expect(tab()).toBeNull();
  expect(root.querySelector(".resident-inspection")).toBeNull();
});

test("a selected Resident tab opens no ordinary board while its presence is unknown", async () => {
  let answer!: (v: unknown) => void;
  app.Resident.mockImplementationOnce(() => new Promise((done) => (answer = done)));
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  expect(app.Board).not.toHaveBeenCalled();
  expect(root.querySelector("iframe, .resident-inspection")).toBeNull();
  expect(root.textContent).toContain("Loading");
  await act(async () => answer({ generation: generationNo, profile_id: "default", data: resident }));
  await flush();
  expect(app.Board).not.toHaveBeenCalled();
  expect(root.querySelector(".resident-inspection")).not.toBeNull();
});

test("a failed Resident lookup can retry without opening an unrelated board", async () => {
  app.Resident.mockRejectedValueOnce(JSON.stringify({ code: "unavailable", message: "Offline", retryable: true }));
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  expect(app.Board).not.toHaveBeenCalled();
  await click(button("Retry"));
  expect(root.querySelector(".resident-inspection")).not.toBeNull();
  expect(app.Board).not.toHaveBeenCalled();
});

test("a confirmed absence falls back to the ordinary board", async () => {
  resident = null;
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  expect(tab()).toBeNull();
  expect(app.Board).toHaveBeenCalledWith("default", "global");
});

test("a presence reply for another profile or a previous profile never shows the tab", async () => {
  app.Resident.mockImplementationOnce(() => reply(resident, "other"));
  await mount();
  expect(tab()).toBeNull();
  render(null, root);
  let late!: (v: unknown) => void;
  app.Resident.mockImplementation((p) => (p === "a" ? new Promise((done) => (late = done)) : reply(null, p as string)));
  await act(async () => render(<GlobalBoardPage store={profileStore("a")} />, root));
  await act(async () => render(<GlobalBoardPage store={profileStore("b")} />, root));
  await flush();
  await act(async () => late({ generation: generationNo, profile_id: "a", data: resident }));
  await flush();
  expect(tab()).toBeNull();
  expect(app.ResidentInspection).not.toHaveBeenCalled();
});

test("cache maintenance shows today's requests apart from conversation usage, and only its state when never granted", async () => {
  selectedBoard.value = { default: residentBoardScope };
  await mount();
  const section = () => root.querySelector("[data-prewarm]")!;
  expect(section().getAttribute("data-prewarm")).toBe("unsupported");
  expect(section().textContent).not.toContain("Today");
  const data = overview();
  data.maintenance = {
    ...data.maintenance!,
    prewarm: "scheduled",
    prewarm_limit: 8,
    prewarm_next: "2026-12-15T11:00:00Z",
    prewarm_usage: { ...data.maintenance!.prewarm_usage, attempts: 3, hits: 1, errors: 1, unknown_usage: 1, input: 12, cache_read: 9000, last_at: "2026-12-15T10:00:00Z", last_outcome: "unknown" },
  };
  app.ResidentInspection.mockImplementationOnce(() => reply(data));
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh"]')!);
  const text = section().textContent!;
  expect(section().getAttribute("data-prewarm")).toBe("scheduled");
  expect(text).toContain("Today (UTC)");
  expect(text).toContain("3 of 8 requests · 1 hits · 1 errors · 0 cancelled · 1 without usage");
  expect(text).toContain("over 2 reported requests");
  expect(text).toContain("unknown · ");
  expect(root.textContent).toContain("A reported cache read is not a measured saving.");
});
