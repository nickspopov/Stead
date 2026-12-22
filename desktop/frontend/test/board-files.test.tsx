// SteadBoard.files: the parent's bridge, the owner's dialog and the in-frame promises.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { callBoardMedia, type Board, type BoardAccess } from "../src/board/api";
import { fileBridge, fileCallsRunning, fileCallsWaiting, maxFileText, maxNewPicture, transfersRunning, type FileReply } from "../src/board/files";
import { BoardFrame } from "../src/board/frame";
import { boardRuntime } from "../src/board/runtime";
import { boardEnvelope } from "../src/board/state";
import { adopt } from "../src/bridge/events";
import { softKeys } from "../src/shell/state";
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
  vi.unstubAllGlobals();
  softKeys.value = false;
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
  for (const text of ["/home/sam/notes", "Read and write", "Edit notes", "/home/sam/old", "Any code in this board can read, change and delete text files in this folder, now and after the agent rewrites it.", "Stead keeps no backups.", "Read and write: text files only", "(read only: text files only)"]) expect(dialog.textContent).toContain(text);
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

test("the dialog says that media is new, and what the board can then do", async () => {
  const text = folder("g1");
  board.files = { request: { ...folder("r1"), media: true }, grant: text };
  await mount();
  await click("Review");
  const dialog = () => root.querySelector("[role=dialog]")!.textContent!;
  for (const part of ["Read and write: text, pictures, video and audio", "(read and write: text files only)", "New: pictures, video and audio. So far you allowed text files only.", "Any code in this board can read, change and delete text files, read pictures, video and audio, and add pictures in this folder"]) expect(dialog()).toContain(part);
  await click("Don't allow");
  // A wider mode for a folder whose media is allowed already is not new media.
  await changed({ request: { ...folder("r2"), media: true }, grant: { ...folder("g1", "read"), media: true } });
  await click("Review");
  expect(dialog()).not.toContain("New:");
  await click("Don't allow");
  // What the board would lose is said as well.
  await changed({ request: { ...folder("r2", "read"), media: true }, grant: folder("g1") });
  await click("Review");
  expect(dialog()).toContain("No longer: changing and adding files.");
  await click("Don't allow");
  await changed({ request: folder("r2"), grant: { ...folder("g1", "read"), media: true } });
  await click("Review");
  expect(dialog()).toContain("No longer: pictures, video and audio.");
  expect(dialog()).not.toContain("changing");
  await click("Don't allow");
  await changed({ request: { ...folder("r3", "read"), media: true } });
  await click("Review");
  expect(dialog()).toContain("Any code in this board can read text files, pictures, video and audio in this folder");
  await click("Allow");
  expect(app.AnswerBoardAccess.mock.lastCall).toEqual(["default", "c1", "r3", "allow-media"]);
});

const piece = (bytes: string, size = bytes.length) => new Response(bytes, { headers: { "Stead-Media": JSON.stringify({ type: "video/mp4", size, version: "v1" }) } });
let pieces: string[] = [];
const media = (op: string, args: Record<string, unknown>) => ((pieces = []), callBoardMedia("default", "global:notes", 4, "g1", op, args, new AbortController().signal, (bytes) => pieces.push(new TextDecoder().decode(bytes))));

test("a media file arrives piece by piece; a refusal of any piece is an error", async () => {
  const fetched = vi.fn<typeof fetch>();
  vi.stubGlobal("fetch", fetched);
  fetched.mockResolvedValueOnce(piece("01234", 8)).mockResolvedValueOnce(piece("567", 8));
  expect(await media("readMedia", { path: "a & b/v.mp4" })).toEqual({ path: "a & b/v.mp4", type: "video/mp4" });
  expect(pieces).toEqual(["01234", "567"]);
  const url = `/media/${generationNo}/default/boards/global%3Anotes/media?revision=4&grant=g1&path=a+%26+b%2Fv.mp4`;
  expect(fetched.mock.calls.map((c) => c[0])).toEqual([`${url}&offset=0&version=`, `${url}&offset=5&version=v1`]);
  fetched.mockResolvedValueOnce(piece("01234", 8)).mockResolvedValueOnce(new Response('{"code":"no_access","message":"m"}', { status: 403 }));
  await expect(media("readMedia", { path: "v.mp4" })).rejects.toEqual({ code: "no_access", message: "m" });
  fetched.mockResolvedValueOnce(piece("", 8));
  await expect(media("readMedia", { path: "v.mp4" })).rejects.toMatchObject({ code: "unavailable" });
  fetched.mockResolvedValueOnce(piece(""));
  expect(await media("readMedia", { path: "empty.mp4" })).toEqual({ path: "empty.mp4", type: "video/mp4" });
  fetched.mockResolvedValueOnce(new Response('{"path":"n.png"}'));
  expect(await media("createPicture", { path: "n.png", blob: new Blob(["png"]) })).toEqual({ path: "n.png" });
  const [target, init] = fetched.mock.lastCall!;
  expect(target).toContain("path=n.png&size=3");
  expect([init!.method, new TextDecoder().decode(init!.body as ArrayBuffer)]).toEqual(["POST", "png"]);
});

test("a phone refuses a file that could end its tab after the first piece", async () => {
  const fetched = vi.fn(() => Promise.resolve(piece("0", (100 << 20) + 1)));
  vi.stubGlobal("fetch", fetched);
  softKeys.value = true;
  await expect(media("readMedia", { path: "v.mp4" })).rejects.toMatchObject({ code: "too_large", message: expect.stringContaining("this device") });
  expect(fetched).toHaveBeenCalledTimes(1);
  fetched.mockImplementation(() => Promise.resolve(piece("012")));
  expect(await media("readMedia", { path: "s.mp4" })).toEqual({ path: "s.mp4", type: "video/mp4" });
});

test("a document's transfers end with it, and none starts without a grant", async () => {
  const signals: AbortSignal[] = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init: RequestInit) => (signals.push(init.signal!), new Promise((_, no) => init.signal!.addEventListener("abort", () => no(new Error("aborted")))))));
  board.files = { grant: { ...folder("g1"), media: true } };
  await mount();
  const old = open();
  for (let id = 1; id <= transfersRunning + 1; id++) await old.send({ id, op: "readMedia", args: { path: "v.mp4" } });
  expect(signals.map((s) => s.aborted)).toEqual(Array(transfersRunning).fill(false));
  await old.send({ id: 9, op: "list", args: {} });
  expect(old.answers).toMatchObject([{ id: 9, result: { entries: [] } }]); // text goes on
  await changed({ grant: { ...folder("g1"), media: true } }, 5);
  await settle();
  expect(signals.map((s) => s.aborted)).toEqual(Array(transfersRunning).fill(true)); // and the waiting one never starts
  await changed({}, 6);
  signals.length = 0;
  app.BoardFiles.mockClear();
  await act(async () => render(null, root));
  await mount();
  const none = open();
  await none.send({ id: 1, op: "readMedia", args: { path: "v.mp4" } });
  expect(none.answers[0].error!.code).toBe("no_access");
  expect(signals).toEqual([]);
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
  for (const blob of [undefined, "png", null, { size: 3 }]) expect((await answer({}, { op: "createPicture", args: { path: "p.png", blob } })).code).toBe("invalid");
  expect((await answer({}, { op: "createPicture", args: { path: "p.png", blob: new Blob([new Uint8Array(maxNewPicture + 1)]) } })).code).toBe("too_large");
  for (const code of ["not_media", "text_only"]) expect((await answer({ code, message: "m" })).code).toBe(code);
});

test("SteadBoard.files resolves with the answer of its own call and rejects with a code; object URLs end with the document", async () => {
  let made = 0;
  const revoked: string[] = [];
  Object.assign(URL, { createObjectURL: () => `blob:null/${++made}`, revokeObjectURL: (url: string) => void revoked.push(url) });
  const { port1, port2 } = new MessageChannel();
  const w = window as unknown as { steadFilesPort?: MessagePort; SteadBoard: { files: Record<string, (...a: unknown[]) => Promise<unknown>> } };
  w.steadFilesPort = port2;
  boardRuntime({ state: {} });
  expect(w.steadFilesPort).toBeUndefined();
  const messages: { id: number }[] = [];
  port1.onmessage = (m) => messages.push(m.data);
  const read = w.SteadBoard.files.read("a.md");
  const write = w.SteadBoard.files.write("a.md", "text", "v1");
  const media = w.SteadBoard.files.readMedia("p.png") as Promise<{ path: string; blob: Blob }>;
  const cut = w.SteadBoard.files.readMedia("cut.png");
  void w.SteadBoard.files.createPicture("n.png", "bytes");
  await settle();
  expect(messages).toMatchObject([
    { op: "read", args: { path: "a.md" } },
    { op: "write", args: { path: "a.md", text: "text", version: "v1" } },
    { op: "readMedia", args: { path: "p.png" } },
    { op: "readMedia", args: { path: "cut.png" } },
    { op: "createPicture", args: { path: "n.png", blob: "bytes" } },
  ]);
  port1.postMessage({ id: messages[1].id, error: { code: "conflict", message: "changed" } });
  port1.postMessage({ id: messages[0].id, result: { text: "one" } });
  await expect(write).rejects.toMatchObject({ code: "conflict", message: "changed" });
  await expect(read).resolves.toEqual({ text: "one" });
  // Two transfers side by side: each gets its own bytes, whole or not at all.
  const bytes = (text: string) => new TextEncoder().encode(text).buffer;
  for (const [i, text] of [[2, "012"], [3, "abc"], [2, "34"]] as const) port1.postMessage({ id: messages[i].id, piece: bytes(text) });
  port1.postMessage({ id: messages[2].id, result: { path: "p.png", type: "image/png" } });
  port1.postMessage({ id: messages[3].id, error: { code: "no_access", message: "revoked" } });
  await expect(cut).rejects.toMatchObject({ code: "no_access" });
  const { path, blob } = await media;
  expect([path, blob.type, await blob.text()]).toEqual(["p.png", "image/png", "01234"]);
  port1.close();
  const urls = [1, 2, 3].map(() => URL.createObjectURL(blob));
  URL.revokeObjectURL(urls[1]);
  expect(revoked).toEqual([urls[1]]);
  window.dispatchEvent(new Event("pagehide"));
  expect(revoked).toEqual([urls[1], urls[0], urls[2]]);
});
