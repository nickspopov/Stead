// SteadBoard.files: the parent's bridge, the owner's dialog and the in-frame promises.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Board, BoardAccess } from "../src/board/api";
import { fileBridge, fileCallsRunning, fileCallsWaiting, maxFileText, type FileReply } from "../src/board/files";
import { BoardFrame } from "../src/board/frame";
import { boardRuntime } from "../src/board/runtime";
import { boardEnvelope } from "../src/board/state";
import { adopt } from "../src/bridge/events";
import { connection, home } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let generationNo = 700;
let board: Board;
const reply = (data: unknown) => Promise.resolve({ generation: generationNo, profile_id: "default", data: structuredClone(data) });
const refuse = (code: string, message = "m") => Promise.reject(JSON.stringify({ code, message, retryable: false }));
const folder = (id: string, mode: "read" | "read-write" = "read-write", path = "/Users/sam/notes") => ({ id, folder: path, mode, reason: "Edit notes", at: "2026-01-01T00:00:00Z" });

beforeEach(() => {
  generationNo += 1;
  board = { scope: "conversation", title: "Notes", html: "<p>x</p>", revision: 4 };
  app = {
    Board: vi.fn<Handler>(() => reply(board)),
    BoardData: vi.fn<Handler>(() => reply({ version: "", sources: {} })),
    BoardFiles: vi.fn<Handler>(() => reply({ entries: [], truncated: false })),
    AnswerBoardAccess: vi.fn<Handler>(() => reply({})),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(generationNo);
  home.value = { home: "/tmp/home", generation: generationNo, connection: "connected" };
  connection.value = "connected";
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

async function mount() {
  await act(async () => render(<BoardFrame profileId="default" scope="c1" empty="none" />, root));
  await flush();
}

let seq = 0;
async function changed(files: BoardAccess, revision = board.revision) {
  board = { ...board, files, revision };
  await act(async () => boardEnvelope({ generation: generationNo, event: { seq: ++seq, cursor: String(seq), profile_id: "default", conversation_id: "c1", kind: "board.changed" } }));
  await flush();
}

const frame = () => root.querySelector("iframe")!;
const button = (name: string) => [...root.querySelectorAll("button")].find((b) => b.textContent!.trim().startsWith(name))!;
const click = async (name: string) => {
  await act(async () => button(name).click());
  await flush();
};

async function call(message: Record<string, unknown>, source: Window | null = frame().contentWindow) {
  const posted = vi.spyOn(frame().contentWindow!, "postMessage");
  window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "files", ...message }, source }));
  await flush();
  const answers = posted.mock.calls.map((c) => c[0] as unknown as FileReply).filter((m) => m.type === "files");
  posted.mockRestore();
  return answers;
}

test("a call goes out with the shown revision and grant, whatever the message says, and only from the shown frame", async () => {
  board.files = { grant: folder("g1") };
  await mount();
  const [answer] = await call({ id: 1, op: "list", args: { path: "" }, scope: "other", revision: 99, grant: "g9", profile: "kira" });
  expect(app.BoardFiles.mock.calls).toEqual([["default", "c1", 4, "g1", "list", { path: "" }]]);
  expect(answer).toMatchObject({ id: 1, result: { entries: [] } });
  expect(await call({ id: 2, op: "list", args: {} }, window)).toEqual([]);
  expect(app.BoardFiles).toHaveBeenCalledTimes(1);
});

test("without a grant the page answers itself; the document never carries the folder", async () => {
  board.files = { request: folder("r1") };
  await mount();
  expect((await call({ id: 1, op: "read", args: { path: "a.md" } }))[0].error!.code).toBe("no_access");
  expect(app.BoardFiles).not.toHaveBeenCalled();
  const posted = vi.spyOn(frame().contentWindow!, "postMessage");
  window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "ready" }, source: frame().contentWindow }));
  expect((posted.mock.calls[0][0] as unknown as { doc: string }).doc).not.toContain("/Users/sam");
});

test("a new folder starts the board again; a revocation and a change of mode leave its document alone", async () => {
  await mount();
  const first = frame();
  await changed({ request: folder("r1") });
  expect(frame()).toBe(first);
  await changed({ grant: folder("g1", "read") });
  const second = frame();
  expect(second).not.toBe(first);
  await changed({ grant: folder("g1", "read-write") });
  await changed({});
  expect(frame()).toBe(second);
  await call({ id: 1, op: "list", args: {} });
  expect(app.BoardFiles.mock.lastCall![3]).toBe("g1"); // the host refuses it
  await changed({ grant: folder("g2", "read", "/Users/sam/other") });
  expect(frame()).not.toBe(second);
});

test("the owner sees folder, mode and reason and answers the request that was shown", async () => {
  board.files = { request: folder("r1"), grant: folder("g1", "read", "/Users/sam/old") };
  await mount();
  expect(root.querySelector("[role=dialog]")).toBeNull();
  await click("Review");
  const dialog = root.querySelector("[role=dialog]")!;
  for (const text of ["/Users/sam/notes", "Read and write", "Edit notes", "/Users/sam/old", "read, change, rename and delete"]) expect(dialog.textContent).toContain(text);
  expect(document.activeElement!.textContent).toBe("Don't allow");
  // The agent replaces the request while the dialog is open: it keeps what the owner read, and so does the answer.
  await changed({ request: folder("r2", "read-write", "/Users/sam/everything") });
  expect(dialog.textContent).not.toContain("everything");
  app.AnswerBoardAccess = vi.fn<Handler>(() => refuse("conflict", "the request changed"));
  await click("Allow");
  expect(app.AnswerBoardAccess.mock.lastCall).toEqual(["default", "c1", "r1", "allow"]);
  expect(root.querySelector("[role=alert]")!.textContent).toBe("the request changed");
  app.AnswerBoardAccess = vi.fn<Handler>(() => reply({}));
  await click("Don't allow");
  expect(app.AnswerBoardAccess.mock.lastCall![3]).toBe("refuse");
  expect(root.querySelector("[role=dialog]")).toBeNull();
  await changed({ request: { ...folder("r2"), refused: true }, grant: folder("g1", "read") });
  expect(button("Review")).toBeUndefined();
  await click("notes");
  await click("Revoke");
  expect(app.AnswerBoardAccess.mock.lastCall).toEqual(["default", "c1", "g1", "revoke"]);
});

test("the bridge bounds calls and keeps codes stable without passing on Stead's own errors", async () => {
  const replies: FileReply[] = [];
  const settle: ((v?: unknown) => void)[] = [];
  const bridge = fileBridge(() => new Promise((r) => settle.push(r)), (m) => replies.push(m));
  for (let id = 0; id < fileCallsRunning + fileCallsWaiting + 1; id++) bridge({ id, op: "read", args: {} });
  expect(settle.length).toBe(fileCallsRunning);
  expect(replies.map((r) => [r.id, r.error!.code])).toEqual([[fileCallsRunning + fileCallsWaiting, "rate_limited"]]);
  settle[0]();
  await new Promise((r) => setTimeout(r));
  expect(settle.length).toBe(fileCallsRunning + 1);

  const answer = async (error: unknown, message: { op?: unknown; args?: unknown } = { op: "read", args: {} }) => {
    let got: FileReply | undefined;
    fileBridge(() => Promise.reject(error), (m) => (got = m))({ id: 1, ...message });
    await new Promise((r) => setTimeout(r));
    return got!.error!;
  };
  expect(await answer({ code: "conflict", message: "changed" })).toEqual({ code: "conflict", message: "changed" });
  for (const code of ["internal", "unavailable", "stale_generation", "profile_unavailable"]) {
    const error = await answer({ code, message: "dial unix /Users/sam/x.sock" });
    expect(error.code).toBe("unavailable");
    expect(error.message).not.toContain("/Users");
  }
  expect((await answer({}, { op: 1, args: {} })).code).toBe("invalid");
  expect((await answer({}, { op: "write", args: null })).code).toBe("invalid");
  expect((await answer({}, { op: "write", args: { text: "x".repeat(maxFileText + 1) } })).code).toBe("too_large");
});

test("SteadBoard.files resolves with the answer of its own call and rejects with a code", async () => {
  boardRuntime({ state: {} });
  const files = (window as unknown as { SteadBoard: { files: Record<string, (...a: unknown[]) => Promise<unknown>> } }).SteadBoard.files;
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  const answer = (m: object) => window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, type: "files", ...m } }));
  const read = files.read("a.md");
  const write = files.write("a.md", "text", "v1");
  const messages = sent.mock.calls.map((c) => c[0] as { id: number });
  expect(messages).toMatchObject([
    { steadBoard: 1, type: "files", op: "read", args: { path: "a.md" } },
    { steadBoard: 1, type: "files", op: "write", args: { path: "a.md", text: "text", version: "v1" } },
  ]);
  answer({ id: messages[1].id, error: { code: "conflict", message: "changed" } });
  answer({ id: messages[0].id, result: { text: "one" } });
  await expect(write).rejects.toMatchObject({ code: "conflict", message: "changed" });
  await expect(read).resolves.toEqual({ text: "one" });
  sent.mockRestore();
});
