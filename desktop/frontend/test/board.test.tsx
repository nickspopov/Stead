// Boards: the sandboxed iframe bridge, the activation guard, the board
// document, the in-frame runtime templates, the panel view and the Board page.
import { options, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { parseBoardAction } from "../src/board/action";
import { boardCSP, boardDocument, boardSandbox } from "../src/board/document";
import { BoardFrame } from "../src/board/frame";
import type { BoardData } from "../src/board/api";
import { dataFeed, pollMs } from "../src/board/data";
import { GlobalBoardPage, installBoard } from "../src/board/index";
import { activationGuard, boardEnvelope, boardUnseen, markSeen, openBoardPanel, selectedBoard } from "../src/board/state";
import { prefs, setPref } from "../src/state/prefs";
import { adopt } from "../src/bridge/events";
import { SidePanel } from "../src/panel";
import { openPanel, panelStack } from "../src/panel/state";
import { slots } from "../src/shell/slots";
import { sections } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let generationNo = 100;
const reply = (data: unknown) => Promise.resolve({ generation: generationNo, profile_id: "default", data: structuredClone(data) });
const board = { scope: "conversation", title: "Questions", template: "questionnaire", data: { topics: [] }, revision: 2, state: { answers: {} } };

beforeEach(() => {
  generationNo += 1;
  app = {
    Board: vi.fn<Handler>((_p, scope) => reply({ ...board, scope: scope === "global" ? "global" : "conversation" })),
    SetBoardState: vi.fn<Handler>(() => reply({})),
    BoardAction: vi.fn<Handler>((_p, _s, requestID) => reply({ request_id: requestID, status: "accepted" })),
    BoardData: vi.fn<Handler>(() => reply({ version: "", sources: {} })),
    Boards: vi.fn<Handler>(() => reply([])),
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
  panelStack.value = [];
  vi.useRealTimers();
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) await Promise.resolve();
    });
  }
}

async function mount(node: preact.ComponentChild) {
  await act(async () => render(node, root));
  await flush();
}

function fromFrame(frame: HTMLIFrameElement, data: unknown) {
  window.dispatchEvent(new MessageEvent("message", { data, source: frame.contentWindow }));
}

test("the board iframe is sandboxed without same origin and renders after the ready handshake", async () => {
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const frame = root.querySelector("iframe")!;
  expect(frame.getAttribute("sandbox")).toBe(boardSandbox);
  expect(boardSandbox).toBe("allow-scripts");
  expect(boardCSP).toContain("form-action 'none'");
  expect(boardCSP).toContain("base-uri 'none'");
  expect(frame.getAttribute("src")).toBe("./board.html");
  const posted = vi.spyOn(frame.contentWindow!, "postMessage");
  fromFrame(frame, { steadBoard: 1, type: "ready" });
  fromFrame(frame, { steadBoard: 1, type: "ready" });
  expect(posted).toHaveBeenCalledTimes(1);
  expect((posted.mock.calls[0][0] as { type: string; doc: string }).doc).toContain(boardCSP);
  // Messages from another window are ignored.
  window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: 1 } }, source: window }));
  fromFrame(frame, { steadBoard: 1, type: "state", state: { a: 2 } });
  await new Promise((r) => setTimeout(r, 650));
  await flush();
  expect(app.SetBoardState).toHaveBeenCalledTimes(1);
  expect(app.SetBoardState.mock.calls[0].slice(1)).toEqual(["c1", 2, { a: 2 }]);
});

function activation(isActive: boolean) {
  Object.defineProperty(navigator, "userActivation", { value: { isActive }, configurable: true });
}

test("a send is forwarded only for an owner click inside the board, at most once per second", async () => {
  await mount(<BoardFrame profileId="default" scope="global" empty="none" />);
  const frame = root.querySelector("iframe")!;
  frame.tabIndex = 0; // jsdom focuses iframes only with a tab index
  const posted = vi.spyOn(frame.contentWindow!, "postMessage");
  const send = async (label = "Submit") => {
    fromFrame(frame, { steadBoard: 1, type: "send", label, payload: { answers: { q: "a" } } });
    await flush();
  };
  // The owner types in the composer (page activation, focus outside the board) while a board timer sends.
  const composer = document.createElement("textarea");
  document.body.appendChild(composer);
  composer.focus();
  activation(true);
  await send();
  expect(app.BoardAction).not.toHaveBeenCalled();
  expect(posted).toHaveBeenLastCalledWith({ steadBoard: 1, type: "rejected", reason: "no click in the board" }, "*");
  expect(document.activeElement).toBe(composer); // a refused send does not take focus from the composer
  // Board script keeps focus in the frame after the owner's activation expired.
  frame.focus();
  activation(false);
  await send();
  expect(app.BoardAction).not.toHaveBeenCalled();
  // A real click on Submit: the page is activated and focus is in this frame.
  frame.focus();
  activation(true);
  await send();
  expect(app.BoardAction).toHaveBeenCalledTimes(1);
  const [, scope, requestID, revision, label, payload] = app.BoardAction.mock.calls[0];
  expect([scope, revision, label, payload]).toEqual(["global", 2, "Submit", { answers: { q: "a" } }]);
  expect(String(requestID)).toMatch(/^desktop-/);
  expect(posted).toHaveBeenLastCalledWith({ steadBoard: 1, type: "sent" }, "*");
  // The parent took focus back, so the same activation cannot send again.
  expect(document.activeElement).not.toBe(frame);
  await send("Again");
  expect(app.BoardAction).toHaveBeenCalledTimes(1);
  frame.focus();
  await send("Again");
  expect(app.BoardAction).toHaveBeenCalledTimes(1);
  expect(posted).toHaveBeenLastCalledWith({ steadBoard: 1, type: "rejected", reason: "too fast" }, "*");
  composer.remove();
  activation(false);
});

test("state saves are coalesced and carry the shown revision; leaving the board document replaces the frame", async () => {
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const frame = root.querySelector("iframe")!;
  for (let i = 0; i < 5; i++) fromFrame(frame, { steadBoard: 1, type: "state", state: { n: i } });
  await new Promise((r) => setTimeout(r, 650));
  await flush();
  expect(app.SetBoardState).toHaveBeenCalledTimes(1);
  expect(app.SetBoardState.mock.calls[0].slice(1)).toEqual(["c1", 2, { n: 4 }]);
  fromFrame(frame, { steadBoard: 1, type: "left" });
  await flush();
  const second = root.querySelector("iframe")!;
  expect(second).not.toBe(frame);
  // board.html and the written document load; a third load is a navigation away.
  second.dispatchEvent(new Event("load"));
  second.dispatchEvent(new Event("load"));
  await flush();
  expect(root.querySelector("iframe")).toBe(second);
  second.dispatchEvent(new Event("load"));
  await flush();
  expect(root.querySelector("iframe")).not.toBe(second);
});

test("a rewritten board renders when its frame is ready before effects run (hidden window, no frames)", async () => {
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const first = root.querySelector("iframe")!;
  fromFrame(first, { steadBoard: 1, type: "ready" });
  app.Board = vi.fn<Handler>(() => reply({ ...board, template: undefined, data: undefined, html: "<p>rewritten</p>", revision: 3 }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  // Preact runs effects after the next animation frame; a hidden window or tab gets none for a while.
  const raf = options.requestAnimationFrame;
  let nextFrame: (() => void) | undefined;
  options.requestAnimationFrame = (cb) => void (nextFrame = cb);
  const until = async (done: () => unknown) => {
    for (let i = 0; i < 100 && !done(); i++) await Promise.resolve();
    expect(done()).toBeTruthy();
  };
  try {
    boardEnvelope({ generation: generationNo, event: { seq: 1, cursor: "x", profile_id: "default", conversation_id: "c1", kind: "board.changed" } });
    await until(() => nextFrame);
    const runEffects = nextFrame!;
    nextFrame = undefined;
    runEffects(); // the refetch effect
    await until(() => root.querySelector("iframe") !== first);
    const second = root.querySelector("iframe")!;
    const posted = vi.spyOn(second.contentWindow!, "postMessage");
    fromFrame(second, { steadBoard: 1, type: "ready" });
    expect(posted).toHaveBeenCalledTimes(1);
    expect((posted.mock.calls[0][0] as { doc: string }).doc).toContain("<p>rewritten</p>");
  } finally {
    options.requestAnimationFrame = raf;
    nextFrame?.();
  }
  await flush();
});

test("activationGuard windows", () => {
  let t = 10_000;
  const g = activationGuard(() => t);
  expect(g.allow(false)).toBe("no click in the board");
  expect(g.allow(true)).toBe("");
  t += 500;
  expect(g.allow(true)).toBe("too fast");
  t += 600;
  expect(g.allow(true)).toBe("");
});

test("board.changed marks the board unseen until shown and refetches a shown board", async () => {
  await mount(<BoardFrame profileId="default" scope="c9" empty="none" />);
  expect(app.Board).toHaveBeenCalledTimes(1);
  await act(async () => boardEnvelope({ generation: generationNo, event: { seq: 1, cursor: "x", profile_id: "default", conversation_id: "c9", kind: "board.changed" } }));
  await flush();
  expect(app.Board).toHaveBeenCalledTimes(2);
  expect(boardUnseen("default", "c9")).toBe(false);
  boardEnvelope({ generation: generationNo, event: { seq: 2, cursor: "y", profile_id: "default", conversation_id: "c-other", kind: "board.changed" } });
  expect(boardUnseen("default", "c-other")).toBe(true);
  markSeen("default", "c-other");
  expect(boardUnseen("default", "c-other")).toBe(false);
  boardEnvelope({ generation: generationNo, event: { seq: 3, cursor: "z", profile_id: "default", kind: "board.changed" } });
  expect(boardUnseen("default", "global")).toBe(true);
});

test("an empty board shows the empty line, not a frame", async () => {
  app.Board = vi.fn<Handler>(() => reply({ scope: "conversation", title: "", revision: 0 }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<BoardFrame profileId="default" scope="c1" empty="No board yet." />);
  expect(root.querySelector("iframe")).toBeNull();
  expect(root.textContent).toContain("No board yet.");
});

test("the conversation board opens in the side panel and the global board is a top section", async () => {
  expect(sections.map((s) => s.id)).toEqual(["conversations", "now", "memory", "board"]);
  const uninstall = installBoard();
  expect(slots.sections.board).toBe(GlobalBoardPage);
  setPref("panelWidth", 360);
  openPanel({ kind: "board", conversationId: "c1" });
  await mount(<SidePanel overlay={false} />);
  expect(root.querySelector("aside.panel")?.getAttribute("aria-label")).toBe("Board");
  expect(root.querySelector("iframe.board-frame")).not.toBeNull();
  await mount(<GlobalBoardPage store={profileStore("default")} />);
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global");
  uninstall();
  expect(slots.sections.board).toBeUndefined();
  setPref("panelWidth", 360);
  openBoardPanel("c2");
  expect(panelStack.value.at(-1)).toEqual({ kind: "board", conversationId: "c2" });
  await mount(<SidePanel overlay={false} />);
  expect(prefs.value.panelWidth).toBe(480);
});

test("boardDocument escapes data and carries the CSP and runtime", () => {
  const doc = boardDocument({ scope: "global", title: "t", revision: 1, template: "table", data: { rows: [["</script><b>x"]] } }, "dark");
  expect(doc).toContain(`content="${boardCSP}"`);
  expect(doc).not.toContain("</script><b>");
  expect(doc).toContain("color-scheme:dark");
  expect(doc).toContain('<div id="stead-board">');
  const raw = boardDocument({ scope: "conversation", title: "t", revision: 1, html: "<p id=x>hi</p>" }, "");
  expect(raw).toContain("<body><p id=x>hi</p></body>");
});

test("board action input reads as a Board label in the transcript", () => {
  expect(parseBoardAction('[board action: Submit answers] (global board "Open [x]", revision 4)\n{"answers":{}}')).toEqual({ label: "Submit answers", origin: 'global board "Open [x]", revision 4', payload: '{"answers":{}}' });
  expect(parseBoardAction('[board action: Go] (global:ops board "Ops", revision 2)\n{}')?.origin).toBe('global:ops board "Ops", revision 2');
  expect(parseBoardAction("[board action: no origin]")).toBeNull();
});

test("a state save refused as a conflict after a rewrite is not announced", async () => {
  const { announcement } = await import("../src/shell/state");
  app.SetBoardState = vi.fn<Handler>(() => Promise.reject(JSON.stringify({ code: "conflict", message: "board changed", retryable: false })));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  announcement.value = "";
  fromFrame(root.querySelector("iframe")!, { steadBoard: 1, type: "state", state: { n: 1 } });
  await new Promise((r) => setTimeout(r, 650));
  await flush();
  expect(app.SetBoardState).toHaveBeenCalledTimes(1);
  expect(announcement.value).toBe("");
});

test("the app CSP allows frames only for the board and Mermaid pages", async () => {
  const fsModule = "node:fs";
  const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
  for (const file of ["index.html", "dist/index.html"]) {
    expect(readFileSync(file, "utf8")).toContain("frame-src wails://wails/board.html wails://wails/mermaid.html\"");
  }
});

const changed = (seq: number, scope: string, conversation = "") =>
  boardEnvelope({ generation: generationNo, event: { seq, cursor: String(seq), profile_id: "default", conversation_id: conversation, kind: "board.changed", payload: { scope } } });

test("the Board page shows a tab per global board; a named change marks its tab and refreshes the list", async () => {
  selectedBoard.value = {};
  const list = [
    { scope: "global", name: "", title: "Shared", conversation_id: "c1", revision: 2 },
    { scope: "global:ops", name: "ops", title: "", conversation_id: "c1", revision: 2 },
  ];
  app.Boards = vi.fn<Handler>(() => reply(list));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);
  const tabs = () => [...root.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
  expect(tabs().map((t) => [t.textContent, t.getAttribute("aria-selected")])).toEqual([["Shared", "true"], ["ops", "false"]]);
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global");
  await act(async () => changed(1, "global:ops"));
  await flush();
  expect(app.Boards).toHaveBeenCalledTimes(2);
  expect(tabs()[1].getAttribute("aria-label")).toBe("ops, changed");
  const before = root.querySelector("iframe");
  await act(async () => tabs()[1].click());
  await flush();
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global:ops");
  // Same revision, another board: a fresh frame, never the previous board's document.
  expect(root.querySelector("iframe")).not.toBe(before);
  expect(tabs()[1].getAttribute("aria-selected")).toBe("true");
  expect(boardUnseen("default", "global:ops")).toBe(false);
  // A conversation board change does not reread the global list.
  changed(2, "conversation", "c1");
  await flush();
  expect(app.Boards).toHaveBeenCalledTimes(2);
  expect(boardUnseen("default", "c1")).toBe(true);
});

test("new data reaches the shown frame by message without reloading it; the same version is not sent again", async () => {
  let version = "v1";
  app.BoardData = vi.fn<Handler>(() => reply({ version, data: { n: version }, sources: { $: { updated_at: new Date().toISOString() } } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<BoardFrame profileId="default" scope="global:ops" empty="none" />);
  const frame = root.querySelector("iframe")!;
  const posted = vi.spyOn(frame.contentWindow!, "postMessage");
  fromFrame(frame, { steadBoard: 1, type: "ready" });
  // The first document already carries the newest data.
  expect((posted.mock.calls[0][0] as { doc: string }).doc).toContain('"data":{"n":"v1"}');
  expect(root.querySelector(".board-fresh")!.textContent).toBe("data now");
  await act(async () => changed(1, "global:ops"));
  await flush();
  expect(posted).toHaveBeenCalledTimes(1);
  version = "v2";
  await act(async () => changed(2, "global:ops"));
  await flush();
  expect(posted).toHaveBeenLastCalledWith({ steadBoard: 1, type: "data", data: { n: "v2" } }, "*");
  expect(root.querySelector("iframe")).toBe(frame);
  expect(app.BoardData.mock.calls.at(-1)!.slice(1)).toEqual(["global:ops", 2, false]);
  await act(async () => root.querySelector<HTMLButtonElement>(".board-refresh")!.click());
  await flush();
  expect(app.BoardData.mock.calls.at(-1)!.slice(1)).toEqual(["global:ops", 2, true]);
  // A hidden page skips change requests and asks once when shown again.
  const calls = app.BoardData.mock.calls.length;
  Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
  await act(async () => changed(3, "global:ops"));
  await flush();
  expect(app.BoardData.mock.calls.length).toBe(calls);
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
  await flush();
  expect(app.BoardData.mock.calls.length).toBe(calls + 1);
});

test("source errors and running sources show beside the title", async () => {
  app.BoardData = vi.fn<Handler>(() => reply({ version: "", sources: { cpu: { error: "exit 1" }, mem: { running: true } } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  expect(root.querySelector(".board-source-err")!.textContent).toBe("cpu: exit 1");
  expect(root.querySelector(".board-meta .spin")).not.toBeNull();
});

test("dataFeed never overlaps requests, coalesces a burst into one more and polls after each answer", async () => {
  vi.useFakeTimers();
  const answers: ((v: BoardData) => void)[] = [];
  const calls: boolean[] = [];
  const delivered: string[] = [];
  const feed = dataFeed(
    (force) => (calls.push(force), new Promise((r) => answers.push(r))),
    (d) => delivered.push(d.version),
    () => {},
  );
  feed.request();
  feed.request();
  feed.request(true);
  expect(calls).toEqual([false]);
  answers[0]({ version: "a", sources: {} });
  await vi.advanceTimersByTimeAsync(0);
  expect(calls).toEqual([false, true]);
  feed.poll(true);
  answers[1]({ version: "b", sources: {} });
  await vi.advanceTimersByTimeAsync(pollMs - 1);
  expect(calls.length).toBe(2);
  await vi.advanceTimersByTimeAsync(1);
  expect(calls.length).toBe(3);
  feed.stop();
  answers[2]({ version: "late", sources: {} });
  await vi.advanceTimersByTimeAsync(pollMs * 3);
  expect(delivered).toEqual(["a", "b"]);
  expect(calls.length).toBe(3);
});
