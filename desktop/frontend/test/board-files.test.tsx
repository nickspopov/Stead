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
const folder = (id: string, mode: "read" | "read-write" = "read-write", path = "/home/sam/notes") => ({ id, folder: path, mode, reason: "Edit notes", at: "2026-01-01T00:00:00Z" });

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

interface Shown {
  /** answers are the messages that reached this document's own port. */
  answers: FileReply[];
  send(message: Record<string, unknown>): Promise<void>;
  doc: string;
  toWindow: unknown[];
}

/** open shows the board document in the present frame, as board.html does, and holds the document's end of its port. */
function open(): Shown {
  const target = frame().contentWindow!;
  const toWindow: unknown[] = [];
  let port: MessagePort | undefined;
  vi.spyOn(target, "postMessage").mockImplementation(((data: unknown, _origin: string, transfer?: Transferable[]) => {
    toWindow.push(data);
    port ??= transfer?.[1] as MessagePort | undefined;
  }) as never);
  window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "ready" }, source: target }));
  const shown: Shown = { answers: [], toWindow, doc: (toWindow[0] as { doc: string }).doc, send: async (message) => (port!.postMessage(message), settle()) };
  port!.onmessage = (m) => shown.answers.push(m.data);
  return shown;
}

const settle = async () => {
  await new Promise((r) => setTimeout(r, 20));
  await flush();
};

test("a call goes out with the shown revision and grant, whatever the message says, and only over the document's port", async () => {
  board.files = { grant: folder("g1") };
  await mount();
  const shown = open();
  await shown.send({ id: 1, op: "list", args: { path: "" }, scope: "other", revision: 99, grant: "g9", profile: "kira" });
  expect(app.BoardFiles.mock.calls).toEqual([["default", "c1", 4, "g1", "list", { path: "" }]]);
  expect(shown.answers).toMatchObject([{ id: 1, result: { entries: [] } }]);
  for (const source of [window, frame().contentWindow]) {
    window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "files", id: 2, op: "list", args: {} }, source }));
  }
  await settle();
  expect(app.BoardFiles).toHaveBeenCalledTimes(1);
});

test("without a grant the page answers itself; the document never carries the folder", async () => {
  board.files = { request: folder("r1") };
  await mount();
  const shown = open();
  await shown.send({ id: 1, op: "read", args: { path: "a.md" } });
  expect(shown.answers[0].error!.code).toBe("no_access");
  expect(app.BoardFiles).not.toHaveBeenCalled();
  expect(shown.doc).not.toContain("/home/sam");
});

// Ids start at 1 in every document, so a late answer in the next one would pass for its own.
const replacements: Record<string, () => Promise<void>> = {
  "a new revision": () => changed({ grant: folder("g1") }, 5),
  "another folder": () => changed({ grant: folder("g2", "read-write", "/home/sam/other") }),
  "another board": async () => {
    await act(async () => render(<BoardFrame key="c2" profileId="default" scope="c2" empty="none" />, root));
    await flush();
  },
  "a navigation the frame reports": async () => {
    window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "left" }, source: frame().contentWindow }));
    await flush();
  },
  "a navigation seen by its load": async () => {
    for (let i = 0; i < 3; i++) frame().dispatchEvent(new Event("load"));
    await flush();
  },
};
for (const [name, replace] of Object.entries(replacements)) {
  test(`after ${name} no answer of the old document reaches the frame, and none of its calls starts`, async () => {
    const answers: ((v: unknown) => void)[] = [];
    app.BoardFiles = vi.fn<Handler>(() => new Promise((r) => answers.push(r)));
    board.files = { grant: folder("g1") };
    await mount();
    const old = open();
    const oldFrame = frame();
    for (let id = 1; id <= fileCallsRunning + 1; id++) await old.send({ id, op: "read", args: { path: `old${id}.md` } });
    expect(answers.length).toBe(fileCallsRunning);
    await replace();
    expect(frame()).not.toBe(oldFrame);
    const next = open();
    await next.send({ id: 1, op: "read", args: { path: "next.md" } });
    await old.send({ id: 9, op: "read", args: { path: "late.md" } });
    for (const answer of answers.splice(0, fileCallsRunning)) answer({ generation: generationNo, profile_id: "default", data: { text: "old" } });
    await settle();
    expect(next.answers).toEqual([]);
    expect(old.answers).toEqual([]);
    expect(JSON.stringify([next.toWindow, old.toWindow])).not.toContain('"old"');
    answers[0]({ generation: generationNo, profile_id: "default", data: { text: "next" } });
    await settle();
    expect(next.answers).toEqual([{ id: 1, result: { text: "next" } }]);
    expect(app.BoardFiles.mock.calls.map((c) => (c[5] as { path: string }).path)).toEqual(["old1.md", "old2.md", "next.md"]);
    expect(app.BoardFiles.mock.lastCall!.slice(1, 4)).toEqual([name === "another board" ? "c2" : "c1", board.revision, board.files!.grant!.id]);
  });
}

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
  await open().send({ id: 1, op: "list", args: {} });
  expect(app.BoardFiles.mock.lastCall![3]).toBe("g1"); // the host refuses it
  await changed({ grant: folder("g2", "read", "/home/sam/other") });
  expect(frame()).not.toBe(second);
});

test("the owner sees folder, mode and reason and answers the request that was shown", async () => {
  board.files = { request: folder("r1"), grant: folder("g1", "read", "/home/sam/old") };
  await mount();
  expect(root.querySelector("[role=dialog]")).toBeNull();
  await click("Review");
  const dialog = root.querySelector("[role=dialog]")!;
  for (const text of ["/home/sam/notes", "Read and write", "Edit notes", "/home/sam/old", "Any code in this board can read, change and delete text files in this folder, now and after the agent rewrites it.", "Stead keeps no backups."]) expect(dialog.textContent).toContain(text);
  expect(document.activeElement!.textContent).toBe("Don't allow");
  // The agent replaces the request while the dialog is open: it keeps what the owner read, and so does the answer.
  await changed({ request: folder("r2", "read-write", "/home/sam/everything") });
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
  expect(root.querySelector("[role=dialog]")!.textContent).not.toContain("Any code");
  await click("Revoke");
  expect(app.AnswerBoardAccess.mock.lastCall).toEqual(["default", "c1", "g1", "revoke"]);
});

test("the bridge bounds calls and keeps codes stable without passing on Stead's own errors", async () => {
  const replies: FileReply[] = [];
  const finish: ((v?: unknown) => void)[] = [];
  const bridge = fileBridge(() => new Promise((r) => finish.push(r)), (m) => replies.push(m)).receive;
  for (let id = 0; id < fileCallsRunning + fileCallsWaiting + 1; id++) bridge({ id, op: "read", args: {} });
  expect(finish.length).toBe(fileCallsRunning);
  expect(replies.map((r) => [r.id, r.error!.code])).toEqual([[fileCallsRunning + fileCallsWaiting, "rate_limited"]]);
  finish[0]();
  await new Promise((r) => setTimeout(r));
  expect(finish.length).toBe(fileCallsRunning + 1);

  const answer = async (error: unknown, message: { op?: unknown; args?: unknown } = { op: "read", args: {} }) => {
    let got: FileReply | undefined;
    fileBridge(() => Promise.reject(error), (m) => (got = m)).receive({ id: 1, ...message });
    await new Promise((r) => setTimeout(r));
    return got!.error!;
  };
  expect(await answer({ code: "conflict", message: "changed" })).toEqual({ code: "conflict", message: "changed" });
  for (const code of ["internal", "unavailable", "stale_generation", "profile_unavailable"]) {
    const error = await answer({ code, message: "dial unix /home/sam/x.sock" });
    expect(error.code).toBe("unavailable");
    expect(error.message).not.toContain("/home");
  }
  expect((await answer({}, { op: 1, args: {} })).code).toBe("invalid");
  expect((await answer({}, { op: "write", args: null })).code).toBe("invalid");
  expect((await answer({}, { op: "exec", args: {} })).code).toBe("invalid");
  for (const args of [{ path: 1 }, { path: "x".repeat(5000) }, { text: null }, { text: "\ud800" }, { recursive: "yes" }]) expect((await answer({}, { op: "write", args })).code).toBe("invalid");
  const passed: unknown[] = [];
  fileBridge((_op, args) => (passed.push(args), Promise.resolve()), () => {}).receive({ id: 1, op: "read", args: { path: "😀.md", junk: "x" } });
  expect(passed).toEqual([{ path: "😀.md" }]);
  expect((await answer({}, { op: "write", args: { text: "x".repeat(maxFileText + 1) } })).code).toBe("too_large");
});

test("SteadBoard.files resolves with the answer of its own call and rejects with a code", async () => {
  const { port1, port2 } = new MessageChannel();
  const w = window as unknown as { steadFilesPort?: MessagePort; SteadBoard: { files: Record<string, (...a: unknown[]) => Promise<unknown>> } };
  w.steadFilesPort = port2;
  boardRuntime({ state: {} });
  expect(w.steadFilesPort).toBeUndefined();
  const messages: { id: number }[] = [];
  port1.onmessage = (m) => messages.push(m.data);
  const read = w.SteadBoard.files.read("a.md");
  const write = w.SteadBoard.files.write("a.md", "text", "v1");
  await settle();
  expect(messages).toMatchObject([
    { op: "read", args: { path: "a.md" } },
    { op: "write", args: { path: "a.md", text: "text", version: "v1" } },
  ]);
  port1.postMessage({ id: messages[1].id, error: { code: "conflict", message: "changed" } });
  port1.postMessage({ id: messages[0].id, result: { text: "one" } });
  await expect(write).rejects.toMatchObject({ code: "conflict", message: "changed" });
  await expect(read).resolves.toEqual({ text: "one" });
  port1.close();
});
