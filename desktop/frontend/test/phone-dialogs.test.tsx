// On a phone, browser Back closes a dialog that a component keeps in its own state (cancel a
// job, a board's folder access, cancel a heartbeat) and nothing else: the screen under it stays
// and no command is sent. The real app at 390 px with real history/popstate.
import { afterEach, beforeEach, expect, test, vi, type Mock } from "vitest";
import type { Conversation, Info, Job, ResidentSettings } from "../src/bridge/types";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const model = { provider: "p", model: "m" };
const conversations: Conversation[] = [
  { id: "c1", title: "One", origin: "local", writable: true, model, active: true, last_run: { id: "r1", status: "running", started_at: new Date().toISOString() } },
];
const job: Job = { ...(fixture("jobs").jobs[0] as Job), conversation_id: "c1", name: "morning-brief" };
const heartbeat: Job = { ...(fixture("jobs").jobs[1] as Job), conversation_id: "res", name: "pulse" };
const settings: ResidentSettings = {
  slack: { dm: false, mentions: false }, autoReply: true, prompt: "", agreement: false,
  budgetTokens: 120000, tailTokens: 24000, segmentTokens: 16000, foldTokens: 2000, foldTargetTokens: 0, mergeFanIn: 4,
  instructions: { communication: true, folding: true, recall: true, memory: true, heartbeat: true, selfManagement: true },
  prewarmDailyLimit: 0, prewarmMinutes: 0, voiceInstructions: "",
};
const folder = { id: "q1", folder: "/home/sam/notes", mode: "read", reason: "Edit notes", at: "2026-01-01T00:00:00Z" };

type Bound = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, Mock<Bound>>;
let jobs: Job[];
let root: HTMLElement;
let dispose: () => void;

beforeEach(async () => {
  vi.resetModules();
  localStorage.clear();
  history.replaceState(null, "");
  window.innerWidth = 390;
  const boards = [
    { scope: "global", name: "", title: "Plans", revision: 1, updated_at: "2026-01-02T00:00:00Z" },
    { scope: "global:b", name: "b", title: "Other", revision: 1, updated_at: "2026-01-01T00:00:00Z" },
  ];
  jobs = [job, heartbeat];
  const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  const fn = (make: Bound) => vi.fn<Bound>(make);
  app = {
    Home: fn(() => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" })),
    Profiles: fn(() => reply({ profiles: [{ id: "default", name: "Stead" }] }, "")),
    Info: fn(() => reply(fixture("info") as Info, "")),
    Conversations: fn(() => reply({ conversations })),
    Jobs: fn(() => reply({ jobs })),
    Resident: fn(() => reply({ id: "res", mode: "on", epoch: 1 })),
    ResidentSettings: fn(() => reply({ mode: "on", epoch: 1, revision: "r1", settings, units: {}, applies: "", instructions: "", voiceCallInstructions: "", slackEnabled: false, prewarm: "unsupported" })),
    Model: fn(() => reply({ conversation_id: "res", effective: model, default: model, applies: "" })),
    Models: fn(() => reply({ models: [] }, "")),
    ProfileWork: fn(() => reply({ trees: [] })),
    ProfileShells: fn(() => reply({ shells: [] })),
    Boards: fn(() => reply(boards)),
    Board: fn((_p, scope) => reply({ scope, title: "Plans", html: "<p>x</p>", revision: 1, files: { request: folder } })),
    BoardData: fn(() => reply({ version: "", sources: {} })),
    JobControl: fn((_p, rid) => reply({ request_id: rid, command_id: "x", type: "job.cancel", conversation_id: "c1", status: "settled" })),
    AnswerBoardAccess: fn(() => reply({})),
    Stop: fn(() => reply({})),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app } };
  root = document.createElement("div");
  document.body.appendChild(root);
  const { boot } = await import("../src/main");
  dispose = boot(root);
  await until(() => root.querySelector(".conv-row"));
});

afterEach(() => {
  dispose();
  root.remove();
});

async function until<T>(get: () => T | null | undefined | false): Promise<T> {
  for (let i = 0; i < 200; i++) {
    const v = get();
    if (v) return v;
    await new Promise((r) => setTimeout(r, 5));
  }
  throw new Error("timed out: " + get);
}
const settle = () => new Promise((r) => setTimeout(r, 50));

const button = (label: string, within: ParentNode = root) =>
  [...within.querySelectorAll<HTMLElement>("button")].find((b) => b.textContent!.trim().startsWith(label) || b.getAttribute("aria-label") === label);
/** press waits for an enabled button, focuses it as a tap does, and clicks it. */
async function press(label: string, within?: ParentNode) {
  const b = await until(() => {
    const found = button(label, within) as HTMLButtonElement | undefined;
    return found && !found.disabled && found;
  });
  b.focus();
  b.click();
  await settle();
}
const nav = (label: string) => press(label, root.querySelector(".sidebar")!);
const dialog = () => [...root.querySelectorAll('[role=dialog][aria-modal=true]:not(.leaving *)')].at(-1);
const title = () => dialog()?.getAttribute("aria-label") ?? null;

async function browserBack() {
  const popped = new Promise<void>((ok) => window.addEventListener("popstate", () => ok(), { once: true }));
  history.back();
  await popped;
  await settle();
}

const screen = () => ({
  now: !!root.querySelector(".now"),
  board: !!root.querySelector(".board-host iframe"),
  panel: !!root.querySelector(".panel-overlay"),
  resident: !!root.querySelector(".resident-sheet"),
  depth: history.state?.steadDepth,
});
const sent = () => [app.JobControl, app.AnswerBoardAccess, app.Stop].map((f) => f.mock.calls.length);

const openNow = () => nav("Now");
const jobRow = () => until(() => root.querySelector(`.nrow[data-id="${job.id}"]`));
const openCancel = async () => press("Cancel", await jobRow());
async function openBoard() {
  await nav("Board");
  await press("Plans", await until(() => root.querySelector(".board-list")));
  await until(() => button("Review"));
}

const dialogs: [string, string, () => Promise<void>, () => Promise<void>, object, object][] = [
  ["cancel a job", `Cancel “${job.name}”?`, openNow, openCancel, { now: true }, { now: false }],
  ["folder access on the Board page", "Give this board access to a folder?", openBoard, () => press("Review"), { board: true }, { board: false }],
  [
    "folder access in a conversation's board panel",
    "Give this board access to a folder?",
    async () => {
      root.querySelector<HTMLElement>(".conv-row")!.click();
      (await until(() => root.querySelector<HTMLElement>(".board-trigger"))).click();
      await until(() => button("Review"));
    },
    () => press("Review"),
    { board: true, panel: true },
    { panel: false },
  ],
  [
    "cancel a heartbeat",
    `Cancel “${heartbeat.name}”?`,
    async () => {
      (await import("../src/resident/open")).openResidentSettings();
      await press("Heartbeats");
    },
    async () => press("Cancel", await until(() => root.querySelector(".rh-job"))),
    { resident: true },
    { resident: false },
  ],
];

test.each(dialogs)("Back closes only the dialog: %s; the second Back leaves the screen", async (_, name, show, open, under, after) => {
  await show();
  const before = screen();
  expect(before).toMatchObject(under);
  await open();
  expect(title()).toBe(name);
  const push = vi.spyOn(history, "pushState");
  await browserBack();
  expect(push).not.toHaveBeenCalled();
  push.mockRestore();
  expect(title()).not.toBe(name);
  expect(screen()).toEqual(before);
  await browserBack();
  expect(screen()).toMatchObject({ ...after, depth: before.depth - 1 });
  expect(sent()).toEqual([0, 0, 0]);
});

test("Back while an answer is pending closes the dialog and leaves the answer alone", async () => {
  await openBoard();
  const before = screen();
  let answered = () => {};
  app.AnswerBoardAccess.mockImplementationOnce(() => new Promise((ok) => (answered = () => ok({ generation: 1, profile_id: "default", data: {} }))));
  await press("Review");
  await press("Allow", dialog());
  await browserBack();
  expect([title(), screen()]).toEqual([null, before]);
  answered();
  await settle();
  expect([title(), screen()]).toEqual([null, before]);
  expect(app.AnswerBoardAccess.mock.calls.map((c) => c.slice(1))).toEqual([["global", "q1", "allow"]]);
});

test("a refusal that is answered late leaves the dialog opened since alone", async () => {
  const grant = { ...folder, id: "g1" };
  let files: object = { request: folder, grant };
  app.Board.mockImplementation((_p, scope) => Promise.resolve({ generation: 1, profile_id: "default", data: { scope, title: "Plans", html: "<p>x</p>", revision: 1, files } }));
  await openBoard();
  let answered = () => {};
  app.AnswerBoardAccess.mockImplementationOnce(() => new Promise((ok) => (answered = () => ok({ generation: 1, profile_id: "default", data: {} }))));
  await press("Review");
  await press("Don't allow", dialog());
  await browserBack();
  await press("notes");
  const opened = [title(), screen()];
  expect(title()).toBe("This board can use a folder");
  files = { request: { ...folder, refused: true }, grant };
  answered();
  await until(() => !button("Review"));
  await settle();
  expect([title(), screen()]).toEqual(opened);
  expect(app.AnswerBoardAccess.mock.calls.map((c) => c.slice(1))).toEqual([["global", "q1", "refuse"]]);
});

const closings: Record<string, () => Promise<unknown>> = {
  "its own Keep": () => press("Keep", dialog()),
  "the job going away": async () => {
    jobs = [heartbeat];
    const { activeStore } = await import("../src/state/profile");
    await (await import("../src/jobs/state")).refreshJobs(activeStore.value);
  },
  "another profile": async () => (await import("../src/shell/data")).switchProfile("other"),
  "Keep in a wide window": async () => {
    const resize = (width: number) => ((window.innerWidth = width), window.dispatchEvent(new Event("resize")));
    resize(1280);
    await settle();
    await press("Keep", dialog());
    resize(390);
  },
};
test.each(Object.entries(closings))("a dialog closed by %s leaves no history entry and no close function behind", async (_, close) => {
  const { closeLocalSheet } = await import("../src/shell/local-sheet");
  await openNow();
  const before = screen();
  await openCancel();
  expect(screen().depth).toBe(before.depth + 1);
  await close();
  await settle();
  expect([title(), closeLocalSheet.value, screen()]).toEqual([null, null, before]);
  await browserBack();
  expect(screen()).toMatchObject({ now: false, depth: before.depth - 1 });
  expect(sent()).toEqual([0, 0, 0]);
});
