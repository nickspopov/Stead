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
import { activationGuard, boardEnvelope, boardUnseen, markSeen, openBoardPanel, phoneBoardOpen, selectedBoard } from "../src/board/state";
import { BoardWindow, parseBoardWindow, setOpenBoardWindow } from "../src/board/window";
import { info, switchProfile } from "../src/shell/data";
import { prefs, setPref } from "../src/state/prefs";
import { adopt } from "../src/bridge/events";
import { SidePanel } from "../src/panel";
import { openPanel, panelStack } from "../src/panel/state";
import { slots } from "../src/shell/slots";
import { sections, windowWidth } from "../src/shell/state";
import { openResidentBoard } from "../src/resident/open";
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

test("an unasked drained does not bypass the save interval; a drain saves what has already arrived at once", async () => {
  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const frame = root.querySelector("iframe")!;
  fromFrame(frame, { steadBoard: 1, type: "ready" });
  app.SetBoardState.mockClear();
  fromFrame(frame, { steadBoard: 1, type: "state", state: { n: 1 } });
  fromFrame(frame, { steadBoard: 1, type: "drained" });
  await flush();
  expect(app.SetBoardState).not.toHaveBeenCalled();
  let done = false;
  const drained = (window as Window & { __steadFlushBoardState?: () => Promise<void> }).__steadFlushBoardState!().then(() => (done = true));
  await flush();
  expect(app.SetBoardState.mock.calls.map((c) => c[3])).toEqual([{ n: 1 }]);
  expect(done).toBe(false);
  fromFrame(frame, { steadBoard: 1, type: "state", state: { n: 2 } });
  fromFrame(frame, { steadBoard: 1, type: "drained" });
  await drained;
  expect(app.SetBoardState.mock.calls.map((c) => c[3])).toEqual([{ n: 1 }, { n: 2 }]);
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

test("the Board page shows a list of global boards; a named change marks its row with a dot and refreshes the list", async () => {
  selectedBoard.value = {};
  setPref("boardListHidden", false);
  const list = [
    { scope: "global", name: "", title: "Shared", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T12:00:00Z" },
    { scope: "global:ops", name: "ops", title: "", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T11:00:00Z" },
  ];
  app.Boards = vi.fn<Handler>(() => reply(list));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);
  const rows = () => [...root.querySelectorAll<HTMLButtonElement>("button[data-board-row]")];
  expect(rows().map((t) => [t.textContent, t.getAttribute("aria-current")])).toEqual([["Shared", "true"], ["ops", null]]);
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global");
  await act(async () => changed(1, "global:ops"));
  await flush();
  expect(app.Boards).toHaveBeenCalledTimes(2);
  expect(rows()[1].getAttribute("aria-label")).toBe("ops, changed");
  expect(rows()[1].closest(".board-item")!.querySelector(".board-row-dot")).not.toBeNull();
  expect(rows()[1].closest(".board-item")!.classList.contains("unseen")).toBe(true);
  const before = root.querySelector("iframe");
  await act(async () => rows()[1].click());
  await flush();
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global:ops");
  // Same revision, another board: a fresh frame, never the previous board's document.
  expect(root.querySelector("iframe")).not.toBe(before);
  expect(rows()[1].getAttribute("aria-current")).toBe("true");
  expect(boardUnseen("default", "global:ops")).toBe(false);
  expect(rows()[1].closest(".board-item")!.querySelector(".board-row-dot")).toBeNull();
  // A conversation board change does not reread the global list.
  changed(2, "conversation", "c1");
  await flush();
  expect(app.Boards).toHaveBeenCalledTimes(2);
  expect(boardUnseen("default", "c1")).toBe(true);
});

test("board list orders pinned first, then newest first, with Recently changed only when pinned", async () => {
  selectedBoard.value = {};
  setPref("boardListHidden", false);
  let list: Array<{ scope: string; name: string; title: string; conversation_id: string; revision: number; updated_at: string; pinned?: number }> = [
    { scope: "global:old", name: "old", title: "Older board", conversation_id: "c1", revision: 1, updated_at: "2026-12-24T10:00:00Z" },
    { scope: "global:new", name: "new", title: "Newer board", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
    { scope: "global:mid", name: "mid", title: "Middle board", conversation_id: "c1", revision: 1, updated_at: "2026-12-24T18:00:00Z" },
  ];
  app.Boards = vi.fn<Handler>(() => reply(list));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);
  const labels = () => [...root.querySelectorAll<HTMLButtonElement>("button[data-board-row]")].map((b) => b.textContent);
  const heads = () => [...root.querySelectorAll(".board-list-head")].map((h) => h.textContent);
  expect(labels()).toEqual(["Newer board", "Middle board", "Older board"]);
  expect(heads()).toEqual([]);

  // Initial board is fixed on opening (Newer board).
  expect(app.Board.mock.calls.at(-1)![1]).toBe("global:new");
  const initialBoardCalls = app.Board.mock.calls.length;

  // Add pins: pinned boards come first in pin order, Recently changed appears,
  // and the shown board does NOT jump away from Newer board.
  list = [
    { ...list[0], pinned: 1 },
    list[1],
    { ...list[2], pinned: 2 },
  ];
  await act(async () =>
    boardEnvelope({ generation: generationNo, event: { seq: 10, cursor: "10", profile_id: "default", conversation_id: "", kind: "snapshot.invalidate", payload: { sections: ["boards"] } } }),
  );
  await flush();
  expect(labels()).toEqual(["Older board", "Middle board", "Newer board"]);
  expect(heads()).toEqual(["Pinned", "Recently changed"]);
  expect(app.Board.mock.calls.length).toBe(initialBoardCalls);
  expect(root.querySelector('button[data-scope="global:new"]')?.getAttribute("aria-current")).toBe("true");
  // Pinning invalidation must not mark boards unseen.
  expect(boardUnseen("default", "global:old")).toBe(false);

  // Another board changing and moving up does not jump away from Newer board either, and stays unseen.
  list = [
    { ...list[0], pinned: 1 },
    list[1],
    { ...list[2], pinned: 2, updated_at: "2026-12-25T12:00:00Z" },
  ];
  await act(async () => changed(11, "global:mid"));
  await flush();
  expect(root.querySelector('button[data-scope="global:new"]')?.getAttribute("aria-current")).toBe("true");
  expect(boardUnseen("default", "global:mid")).toBe(true);
});

test("board list search filters boards and row menu pins via daemon", async () => {
  selectedBoard.value = {};
  setPref("boardListHidden", false);
  info.value = { protocol_version: 2, capabilities: ["board", "board.pin"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
  let pinned = 0;
  const list = () => [
    { scope: "global:ops", name: "ops", title: "Service status", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z", pinned },
    { scope: "global:plan", name: "plan", title: "Weekly plan", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z" },
  ];
  app.Boards = vi.fn<Handler>(() => reply(list()));
  app.PinBoard = vi.fn<Handler>((_p, _scope, next) => {
    pinned = next ? 1 : 0;
    boardEnvelope({ generation: generationNo, event: { seq: 20, cursor: "20", profile_id: "default", conversation_id: "", kind: "snapshot.invalidate", payload: { sections: ["boards"] } } });
    return reply({});
  });
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);

  // Search filters by title.
  const search = root.querySelector<HTMLInputElement>('input[placeholder="Find a board"]')!;
  await act(async () => {
    search.value = "weekly";
    search.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect([...root.querySelectorAll("button[data-board-row]")].map((b) => b.textContent)).toEqual(["Weekly plan"]);
  await act(async () => {
    search.value = "";
    search.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect([...root.querySelectorAll("button[data-board-row]")].map((b) => b.textContent)).toEqual(["Service status", "Weekly plan"]);

  // Row menu button names the board and offers Pin; pinning triggers one reload (via invalidation, not double).
  const more = root.querySelector<HTMLButtonElement>('.board-item[data-scope="global:ops"] .board-row-more')!;
  expect(more.getAttribute("aria-label")).toBe("Board actions for Service status");
  const callsBeforePin = app.Boards.mock.calls.length;
  await act(async () => more.click());
  const pinBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes("Pin"))!;
  expect(pinBtn.textContent).toContain("Pin");
  await act(async () => pinBtn.click());
  await flush();
  expect(app.PinBoard).toHaveBeenCalledWith("default", "global:ops", true);
  expect(app.Boards).toHaveBeenCalledTimes(callsBeforePin + 1);
  expect([...root.querySelectorAll(".board-list-head")].map((h) => h.textContent)).toEqual(["Pinned", "Recently changed"]);
});

test("hide board list persists preference, keeps focus, and keyboard arrows move without opening until Enter", async () => {
  selectedBoard.value = {};
  setPref("boardListHidden", false);
  info.value = { protocol_version: 2, capabilities: ["board", "board.pin"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
  const list = [
    { scope: "global:a", name: "a", title: "Alpha", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
    { scope: "global:b", name: "b", title: "Beta", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z" },
  ];
  app.Boards = vi.fn<Handler>(() => reply(list));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);

  const rows = () => [...root.querySelectorAll<HTMLButtonElement>("button[data-board-row]")];
  rows()[0].focus();
  await act(async () => {
    rows()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
  });
  expect(document.activeElement).toBe(rows()[1]);
  // List uses role="list" (never listbox/option) and action buttons are keyboard-reachable.
  expect(root.querySelector(".board-list")?.getAttribute("role")).toBe("list");
  expect(root.querySelector('[role="listbox"], [role="option"]')).toBeNull();
  const moreBtns = [...root.querySelectorAll<HTMLButtonElement>(".board-row-more")];
  expect(moreBtns.length).toBe(2);
  expect(moreBtns.every((b) => b.tabIndex >= 0)).toBe(true);
  // Arrow only moved focus; Alpha is still selected until Enter/click.
  expect(rows()[0].getAttribute("aria-current")).toBe("true");
  await act(async () => rows()[1].click());
  await flush();
  expect(rows()[1].getAttribute("aria-current")).toBe("true");

  // Hide the list and confirm pref + focus stays on toggle button (and button has no pressed .on class).
  const toggle = root.querySelector<HTMLButtonElement>(".board-list-toggle")!;
  expect(toggle.classList.contains("on")).toBe(false);
  await act(async () => toggle.click());
  await flush();
  expect(prefs.value.boardListHidden).toBe(true);
  expect(root.querySelector(".board-list-col")).toBeNull();
  expect(document.activeElement).toBe(root.querySelector(".board-list-toggle"));
  setPref("boardListHidden", false);
});

test("board window validates scope and profile, and popout button only shows when openBoardWindow is set", async () => {
  expect(parseBoardWindow("")).toBeNull();
  expect(parseBoardWindow("?board=../etc&profile=default")?.error).toMatch(/not valid/i);
  expect(parseBoardWindow("?board=global:Bad!&profile=default")?.error).toMatch(/not valid/i);
  expect(parseBoardWindow("?board=global:ops")?.error).toMatch(/profile/i);
  expect(parseBoardWindow("?board=global:ops&profile=default")).toEqual({ scope: "global:ops", profile: "default" });

  // Wrong scope shows a normal message without calling Board.
  await mount(<BoardWindow target={parseBoardWindow("?board=../bad&profile=default")!} />);
  expect(root.textContent).toContain("This board address is not valid.");
  expect(app.Board).not.toHaveBeenCalled();

  // Unknown profile shows a normal message.
  app.Home = vi.fn<Handler>(() => Promise.resolve({ home: "/tmp/h", generation: generationNo }));
  app.Profiles = vi.fn<Handler>(() => Promise.resolve({ generation: generationNo, profile_id: "", data: { profiles: [{ id: "default", name: "Default", state: "running" }] } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=ghost")!} />);
  await flush();
  await flush();
  expect(root.textContent).toContain('Unknown agent profile "ghost"');

  // Valid board window mounts sandboxed iframe without popout button and sets document.title.
  setOpenBoardWindow(vi.fn());
  await mount(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} />);
  await flush();
  await flush();
  expect(root.querySelector("iframe")?.getAttribute("sandbox")).toBe(boardSandbox);
  expect(root.querySelector(".board-popout")).toBeNull();
  expect(document.title).toBe("Questions");

  // Desktop (openBoardWindow = null): no popout button.
  setOpenBoardWindow(null);
  await mount(<BoardFrame profileId="default" scope="global:ops" empty="none" />);
  expect(root.querySelector(".board-popout")).toBeNull();

  // Web (openBoardWindow set): popout button beside refresh calls openBoardWindow.
  const opened = vi.fn();
  setOpenBoardWindow(opened);
  await mount(<BoardFrame key="web" profileId="default" scope="global:ops" empty="none" />);
  const popout = root.querySelector<HTMLButtonElement>(".board-popout")!;
  expect(popout).not.toBeNull();
  popout.click();
  expect(opened).toHaveBeenCalledWith("default", "global:ops");
  setOpenBoardWindow(null);
  phoneBoardOpen.value = false;
});

test("opening Resident board on a phone opens the board view instead of landing on the list", async () => {
  const prevWidth = windowWidth.value;
  try {
    windowWidth.value = 390;
    selectedBoard.value = {};
    info.value = { protocol_version: 2, capabilities: ["board", "board.pin", "resident.inspection"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
    app.Boards = vi.fn<Handler>(() =>
      reply([
        { scope: "global:a", name: "a", title: "Alpha", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
        { scope: "global:b", name: "b", title: "Beta", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z" },
      ]),
    );
    app.Resident = vi.fn<Handler>(() => reply({ id: "res-1" }));
    app.ResidentInspection = vi.fn<Handler>(() => reply({ resident_id: "res-1", lifecycle: { mode: "on", epoch: 1 }, runs: { items: [] }, folds: { items: [] } }));
    window.go = { main: { App: app as unknown as Record<string, Handler> } };
    openResidentBoard("default");
    expect(phoneBoardOpen.value).toBe(true);
    await mount(<GlobalBoardPage store={profileStore("default")} />);
    await flush();
    expect(phoneBoardOpen.value).toBe(true);
    expect(root.querySelector(".board-list-col")).toBeNull();
    expect(root.querySelector(".resident-inspection")).not.toBeNull();
  } finally {
    windowWidth.value = prevWidth;
    phoneBoardOpen.value = false;
  }
});

test("B1: before list loads shows Loading without phantom read; hidden document or failed read keeps unseen dot (global & panel)", async () => {
  const prevWidth = windowWidth.value;
  try {
    windowWidth.value = 390;
    selectedBoard.value = {};
    phoneBoardOpen.value = false;
    changed(30, "global");
    expect(boardUnseen("default", "global")).toBe(true);

    let resolveList!: (v: unknown) => void;
    app.Boards = vi.fn<Handler>(() => new Promise((r) => (resolveList = r)));
    window.go = { main: { App: app as unknown as Record<string, Handler> } };
    await mount(<GlobalBoardPage store={profileStore("default")} />);
    expect(root.textContent).toContain("Loading…");
    expect(app.Board).not.toHaveBeenCalled();
    expect(boardUnseen("default", "global")).toBe(true);

    resolveList(
      await reply([
        { scope: "global", name: "", title: "Shared", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T10:00:00Z" },
        { scope: "global:ops", name: "ops", title: "Ops", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T09:00:00Z" },
      ]),
    );
    await flush();
    // On phone list, global was never opened and stays unseen.
    expect(app.Board).not.toHaveBeenCalled();
    expect(boardUnseen("default", "global")).toBe(true);

    // Conversation panel board while document is hidden: stays unseen until visibilitychange -> visible.
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    changed(31, "conversation", "c-panel");
    expect(boardUnseen("default", "c-panel")).toBe(true);
    await mount(<BoardFrame profileId="default" scope="c-panel" empty="none" />);
    expect(boardUnseen("default", "c-panel")).toBe(true);
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    await flush();
    expect(boardUnseen("default", "c-panel")).toBe(false);

    // Failed read does not clear unseen.
    changed(32, "conversation", "c-fail");
    app.Board = vi.fn<Handler>(() => Promise.reject(new Error("offline")));
    await mount(<BoardFrame profileId="default" scope="c-fail" empty="none" />);
    expect(boardUnseen("default", "c-fail")).toBe(true);
  } finally {
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    windowWidth.value = prevWidth;
    phoneBoardOpen.value = false;
  }
});

test("B2: switching agents isolates state and failed initial list shows Retry without touching remembered choice", async () => {
  selectedBoard.value = { b: "global:saved" };
  setPref("boardListHidden", false);
  let failB = true;
  app.Boards = vi.fn<Handler>((p) => {
    if (p === "a") {
      return Promise.resolve({
        generation: generationNo,
        profile_id: "a",
        data: [
          { scope: "global", name: "", title: "Global A", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
          { scope: "global:ops", name: "ops", title: "Ops A", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z" },
        ],
      });
    }
    if (failB) return Promise.reject(new Error("unavailable"));
    return Promise.resolve({
      generation: generationNo,
      profile_id: "b",
      data: [{ scope: "global:saved", name: "saved", title: "Saved B", conversation_id: "c2", revision: 1, updated_at: "2026-12-25T10:00:00Z" }],
    });
  });
  app.Board = vi.fn<Handler>((p) => Promise.resolve({ generation: generationNo, profile_id: p, data: { scope: "global", title: "T", html: "<p>x</p>", revision: 1 } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };

  const storeA = profileStore("a");
  const storeB = profileStore("b");
  await mount(<GlobalBoardPage store={storeA} />);
  expect(root.textContent).toContain("Global A");

  // Switch to B while B's list fails: A's rows vanish, Retry shows, B's saved selection stays, no readBoard(B, global).
  const boardCallsBeforeB = app.Board.mock.calls.length;
  await mount(<GlobalBoardPage store={storeB} />);
  expect(root.textContent).not.toContain("Global A");
  expect(root.textContent).toContain("unavailable");
  expect(app.Board.mock.calls.length).toBe(boardCallsBeforeB);
  expect(selectedBoard.value.b).toBe("global:saved");

  // Retry succeeds and opens B's remembered board.
  failB = false;
  await act(async () => root.querySelector<HTMLButtonElement>("button")!.click());
  await flush();
  expect(app.Board.mock.calls.at(-1)).toEqual(["b", "global:saved"]);
});

test("B3: reconnect, resync and all-section invalidation refresh list and frame without unseen dot or iframe remount; window retries on reconnect", async () => {
  selectedBoard.value = {};
  setPref("boardListHidden", false);
  app.Boards = vi.fn<Handler>(() =>
    reply([
      { scope: "global:a", name: "a", title: "Alpha", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T10:00:00Z" },
      { scope: "global:b", name: "b", title: "Beta", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T09:00:00Z" },
    ]),
  );
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  await mount(<GlobalBoardPage store={profileStore("default")} />);
  const frameBefore = root.querySelector("iframe");
  const listCalls0 = app.Boards.mock.calls.length;
  const boardCalls0 = app.Board.mock.calls.length;

  await act(async () => boardEnvelope({ generation: generationNo, state: "connected" }));
  await flush();
  expect(app.Boards.mock.calls.length).toBe(listCalls0 + 1);
  expect(app.Board.mock.calls.length).toBe(boardCalls0 + 1);
  expect(root.querySelector("iframe")).toBe(frameBefore);
  expect(boardUnseen("default", "global:a")).toBe(false);

  await act(async () => boardEnvelope({ generation: generationNo, event: { seq: 40, cursor: "40", profile_id: "default", conversation_id: "", kind: "resync" } }));
  await flush();
  expect(app.Boards.mock.calls.length).toBe(listCalls0 + 2);
  expect(app.Board.mock.calls.length).toBe(boardCalls0 + 2);
  expect(root.querySelector("iframe")).toBe(frameBefore);

  await act(async () =>
    boardEnvelope({ generation: generationNo, event: { seq: 41, cursor: "41", profile_id: "default", conversation_id: "", kind: "snapshot.invalidate", payload: { sections: [] } } }),
  );
  await flush();
  expect(app.Boards.mock.calls.length).toBe(listCalls0 + 3);
  expect(app.Board.mock.calls.length).toBe(boardCalls0 + 3);

  // Standalone BoardWindow retries failed bootstrap on reconnect.
  let online = false;
  app.Home = vi.fn<Handler>(() => (online ? Promise.resolve({ home: "/tmp/h", generation: generationNo }) : Promise.reject(new Error("down"))));
  app.Profiles = vi.fn<Handler>(() => Promise.resolve({ generation: generationNo, profile_id: "", data: { profiles: [{ id: "default", name: "Default", state: "running" }] } }));
  await mount(<BoardWindow target={parseBoardWindow("?board=global:a&profile=default")!} />);
  await flush();
  expect(root.textContent).toContain("Board unavailable");
  online = true;
  await act(async () => boardEnvelope({ generation: generationNo, state: "connected" }));
  await flush();
  await flush();
  expect(root.querySelector("iframe")?.getAttribute("sandbox")).toBe(boardSandbox);
});

test("B4 & N2: one-board delayed Resident keeps phoneBoardOpen; phone tap and Back restore focus", async () => {
  const prevWidth = windowWidth.value;
  try {
    windowWidth.value = 390;
    selectedBoard.value = {};
    info.value = { protocol_version: 2, capabilities: ["board", "board.pin", "resident.inspection"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
    let resolveResident!: (v: unknown) => void;
    app.Boards = vi.fn<Handler>(() => reply([{ scope: "global", name: "", title: "Only", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" }]));
    app.Resident = vi.fn<Handler>(() => new Promise((r) => (resolveResident = r)));
    app.ResidentInspection = vi.fn<Handler>(() => reply({ resident_id: "res-1", lifecycle: { mode: "on", epoch: 1 }, runs: { items: [] }, folds: { items: [] } }));
    window.go = { main: { App: app as unknown as Record<string, Handler> } };

    openResidentBoard("default");
    await mount(<GlobalBoardPage store={profileStore("default")} />);
    // Boards resolved (1 entry) while Resident is still pending: stays Loading and keeps phoneBoardOpen=true.
    expect(phoneBoardOpen.value).toBe(true);
    expect(root.textContent).toContain("Loading…");
    resolveResident(await reply({ id: "res-1" }));
    await flush();
    expect(phoneBoardOpen.value).toBe(true);
    expect(root.querySelector(".resident-inspection")).not.toBeNull();

    // Phone Back from board to list focuses the previously opened row; tapping opens board and focuses main.
    await act(async () => { phoneBoardOpen.value = false; });
    await flush();
    expect(document.activeElement).toBe(root.querySelector('button[data-scope="system:resident"]'));
    const onlyRow = root.querySelector<HTMLButtonElement>('button[data-scope="global"]')!;
    onlyRow.focus();
    await act(async () => onlyRow.click());
    await flush();
    expect(document.activeElement).toBe(root.querySelector(".board-main"));
  } finally {
    windowWidth.value = prevWidth;
    phoneBoardOpen.value = false;
  }
});

test("state table: transient read failure keeps iframe mounted (global, panel, window); not_found replaces it", async () => {
  const boardDoc = { scope: "global:a", name: "a", title: "Alpha", html: "<p>a</p>", revision: 2, updated_at: "2026-12-25T10:00:00Z" };
  let boardMode: "ok" | "transient" | "not_found" = "ok";
  app.Boards = vi.fn<Handler>(() => reply([{ scope: "global:a", name: "a", title: "Alpha", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T10:00:00Z" }]));
  app.Board = vi.fn<Handler>(() => {
    if (boardMode === "transient") return Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon reconnecting", retryable: true }));
    if (boardMode === "not_found") return Promise.reject(JSON.stringify({ code: "not_found", message: "board removed", retryable: false }));
    return reply(boardDoc);
  });
  app.Home = vi.fn<Handler>(() => Promise.resolve({ home: "/tmp/h", generation: generationNo }));
  app.Profiles = vi.fn<Handler>(() => Promise.resolve({ generation: generationNo, profile_id: "", data: { profiles: [{ id: "default", name: "Default", state: "running" }] } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };

  for (const surface of ["global", "panel", "window"] as const) {
    boardMode = "ok";
    selectedBoard.value = {};
    if (surface === "global") await mount(<GlobalBoardPage store={profileStore("default")} />);
    else if (surface === "panel") await mount(<BoardFrame key="panel-t" profileId="default" scope="c-panel" empty="none" />);
    else {
      await mount(<BoardWindow target={parseBoardWindow("?board=global:a&profile=default")!} />);
      await flush();
    }
    const frameBefore = root.querySelector("iframe")!;
    expect(frameBefore).not.toBeNull();

    // Transient background read failure keeps the exact same iframe mounted and shows a non-destructive notice.
    boardMode = "transient";
    await act(async () => boardEnvelope({ generation: generationNo, state: "connected" }));
    await flush();
    expect(root.querySelector("iframe")).toBe(frameBefore);
    expect(root.querySelector(".board-source-err")?.textContent).toContain("daemon reconnecting");

    // Next successful read clears the notice and still keeps the same iframe at the same revision.
    boardMode = "ok";
    await act(async () => boardEnvelope({ generation: generationNo, state: "connected" }));
    await flush();
    expect(root.querySelector("iframe")).toBe(frameBefore);
    expect(root.querySelector(".board-source-err")).toBeNull();

    // Confirmed removal (not_found) replaces the shown document.
    boardMode = "not_found";
    await act(async () => boardEnvelope({ generation: generationNo, state: "connected" }));
    await flush();
    expect(root.querySelector("iframe")).toBeNull();
    expect(root.textContent).toContain("board removed");
  }
});

test("state table: general resync without profile_id refreshes BoardData on global, panel and window; failed data or earlier tick never clears unseen", async () => {
  let version = "v1";
  let failData = false;
  app.Boards = vi.fn<Handler>(() =>
    reply([
      { scope: "global:a", name: "a", title: "Alpha", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T10:00:00Z" },
      { scope: "global:b", name: "b", title: "Beta", conversation_id: "c1", revision: 2, updated_at: "2026-12-25T09:00:00Z" },
    ]),
  );
  app.BoardData = vi.fn<Handler>(() => {
    if (failData) return Promise.reject(new Error("network down"));
    return reply({ version, data: { v: version }, sources: {} });
  });
  app.Home = vi.fn<Handler>(() => Promise.resolve({ home: "/tmp/h", generation: generationNo }));
  app.Profiles = vi.fn<Handler>(() => Promise.resolve({ generation: generationNo, profile_id: "", data: { profiles: [{ id: "default", name: "Default", state: "running" }] } }));
  window.go = { main: { App: app as unknown as Record<string, Handler> } };

  // General resync without profile_id refreshes Boards, Board and BoardData without remounting iframe.
  for (const surface of ["global", "panel", "window"] as const) {
    version = "v1";
    failData = false;
    selectedBoard.value = {};
    if (surface === "global") await mount(<GlobalBoardPage store={profileStore("default")} />);
    else if (surface === "panel") await mount(<BoardFrame key="panel-r" profileId="default" scope="c-resync" empty="none" />);
    else {
      await mount(<BoardWindow target={parseBoardWindow("?board=global:a&profile=default")!} />);
      await flush();
    }
    const frame = root.querySelector("iframe")!;
    const posted = vi.spyOn(frame.contentWindow!, "postMessage");
    fromFrame(frame, { steadBoard: 1, type: "ready" });
    const dataCallsBefore = app.BoardData.mock.calls.length;
    const listCallsBefore = app.Boards.mock.calls.length;

    version = "v2";
    await act(async () => boardEnvelope({ generation: generationNo, event: { seq: 50, cursor: "50", profile_id: "", conversation_id: "", kind: "resync" } }));
    await flush();
    expect(app.BoardData.mock.calls.length).toBeGreaterThan(dataCallsBefore);
    expect(posted).toHaveBeenLastCalledWith({ steadBoard: 1, type: "data", data: { v: "v2" } }, "*");
    expect(root.querySelector("iframe")).toBe(frame);
    if (surface === "global") {
      expect(app.Boards.mock.calls.length).toBeGreaterThan(listCallsBefore);
    }
  }

  // Hidden page + failing BoardData on return keeps unseen=true on both global and panel boards.
  try {
    for (const [scope, conv] of [
      ["global:a", ""],
      ["conversation", "c-hidden-fail"],
    ] as const) {
      const targetScope = conv || scope;
      failData = false;
      Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
      await mount(<BoardFrame key={targetScope} profileId="default" scope={targetScope} empty="none" />);
      Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
      await act(async () => changed(60, scope, conv));
      await act(async () => changed(61, scope, conv));
      await flush();
      expect(boardUnseen("default", targetScope)).toBe(true);

      failData = true;
      Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
      await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
      await flush();
      expect(boardUnseen("default", targetScope)).toBe(true);
    }

    // Earlier data completion must not clear a later tick that arrived while it was in flight.
    let resolveFirst!: (v: unknown) => void;
    let first = true;
    app.BoardData = vi.fn<Handler>(() => {
      if (first) {
        first = false;
        return new Promise((r) => (resolveFirst = r));
      }
      return Promise.reject(new Error("second failed"));
    });
    changed(70, "conversation", "c-race");
    await mount(<BoardFrame key="c-race" profileId="default" scope="c-race" empty="none" />);
    // While tick 1's BoardData is in flight, tick 2 arrives.
    await act(async () => changed(71, "conversation", "c-race"));
    resolveFirst(await reply({ version: "v1", data: { n: 1 }, sources: {} }));
    await flush();
    // Tick 1 resolved, tick 2's fetch failed -> still unseen!
    expect(boardUnseen("default", "c-race")).toBe(true);
  } finally {
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  }
});

test("state table: own pin with lost invalidation event reloads list once without repeating write; ordinary phone agent switch starts at list", async () => {
  const prevWidth = windowWidth.value;
  try {
    // 1. Own pin with NO invalidation event reloads list once, never repeats PinBoard.
    selectedBoard.value = {};
    setPref("boardListHidden", false);
    info.value = { protocol_version: 2, capabilities: ["board", "board.pin"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
    let pinned = 0;
    app.Boards = vi.fn<Handler>(() =>
      reply([
        { scope: "global:first", name: "first", title: "First", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
        { scope: "global:second", name: "second", title: "Second", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z", pinned },
      ]),
    );
    app.PinBoard = vi.fn<Handler>((_p, _scope, next) => {
      pinned = next ? 1 : 0;
      return reply({}); // No snapshot.invalidate emitted!
    });
    window.go = { main: { App: app as unknown as Record<string, Handler> } };
    await mount(<GlobalBoardPage store={profileStore("default")} />);
    const callsBefore = app.Boards.mock.calls.length;
    const more = root.querySelector<HTMLButtonElement>('.board-item[data-scope="global:second"] .board-row-more')!;
    await act(async () => more.click());
    const pinBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes("Pin"))!;
    await act(async () => pinBtn.click());
    await flush();
    expect(app.PinBoard).toHaveBeenCalledTimes(1);
    expect(app.Boards).toHaveBeenCalledTimes(callsBefore + 1);
    expect([...root.querySelectorAll(".board-list-head")].map((h) => h.textContent)).toEqual(["Pinned", "Recently changed"]);

    // 2. Ordinary agent switch on phone to agent C whose remembered selection is Resident starts at C's list, not detail.
    windowWidth.value = 390;
    selectedBoard.value = { a: "global:a1", c: "system:resident" };
    phoneBoardOpen.value = false;
    info.value = { protocol_version: 2, capabilities: ["board", "board.pin", "resident.inspection"], default_model: { provider: "", model: "" }, limits: {} as never } as never;
    app.Boards = vi.fn<Handler>((p) =>
      Promise.resolve({
        generation: generationNo,
        profile_id: p,
        data: [
          { scope: "global:a1", name: "a1", title: "Board 1", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T10:00:00Z" },
          { scope: "global:a2", name: "a2", title: "Board 2", conversation_id: "c1", revision: 1, updated_at: "2026-12-25T09:00:00Z" },
        ],
      }),
    );
    app.Resident = vi.fn<Handler>((p) => Promise.resolve({ generation: generationNo, profile_id: p, data: { id: "res-c" } }));
    app.Board = vi.fn<Handler>((p) => Promise.resolve({ generation: generationNo, profile_id: p, data: { scope: "global:a1", title: "Board 1", html: "<p>1</p>", revision: 1 } }));
    await mount(<GlobalBoardPage store={profileStore("a")} />);
    await act(async () => root.querySelector<HTMLButtonElement>('button[data-scope="global:a1"]')!.click());
    await flush();
    expect(phoneBoardOpen.value).toBe(true);
    // Switch from A to C (ordinary agent switch, not openResidentBoard): must land on C's list!
    await act(async () => switchProfile("c"));
    await mount(<GlobalBoardPage store={profileStore("c")} />);
    expect(phoneBoardOpen.value).toBe(false);
    expect(root.querySelector(".board-list-col")).not.toBeNull();
    expect(root.querySelector(".resident-inspection")).toBeNull();
  } finally {
    windowWidth.value = prevWidth;
    phoneBoardOpen.value = false;
  }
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
