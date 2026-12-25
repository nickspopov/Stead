import { afterEach, describe, expect, test, vi } from "vitest";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installDesktopBoardWindows } from "../src/board/desktop-opener";
import { installBoardWindowBridge, maxBoardRPCBytes } from "../src/board/desktop-window";
import { announcement } from "../src/shell/state";
import { BoardFrame } from "../src/board/frame";
import { boardEnvelope } from "../src/board/state";
import { createWebHost } from "../src/web/host";
import { BoardWindow, canOpenBoardWindow, parseBoardWindow, setOpenBoardWindow } from "../src/board/window";
import { adopt, generation } from "../src/bridge/events";
import { prefs, setPref } from "../src/state/prefs";

const flush = async (n = 3) => {
  for (let i = 0; i < n; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

describe("desktop board windows", () => {
  let root: HTMLDivElement | null = null;

  afterEach(() => {
    if (root) {
      render(null, root);
      root.remove();
      root = null;
    }
    setOpenBoardWindow(null);
    delete window.__steadInitialPrefs;
  });

  test("installDesktopBoardWindows enables popout and syncs prefs only when board_windows is true", async () => {
    const openWindow = vi.fn().mockResolvedValue(undefined);
    const setPrefs = vi.fn().mockResolvedValue(undefined);
    window.runtime = { EventsOn: () => () => {} };
    window.go = {
      main: {
        App: {
          Home: vi.fn().mockResolvedValue({ home: "/tmp/h", generation: 1, board_windows: true }),
          Board: vi.fn().mockResolvedValue({ generation: 1, profile_id: "default", data: { scope: "global:ops", title: "Ops", html: "<p>x</p>", revision: 1 } }),
          OpenBoardWindow: openWindow,
          SetBoardWindowPrefs: setPrefs,
        },
      },
    };
    adopt(1);

    const dispose = installDesktopBoardWindows();
    await flush();
    expect(canOpenBoardWindow()).toBe(true);

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardFrame profileId="default" scope="global:ops" empty="empty" />, root!);
    });
    await flush();

    const btn = root.querySelector<HTMLButtonElement>(".board-popout");
    expect(btn).not.toBeNull();
    btn!.click();
    expect(openWindow).toHaveBeenCalledWith("default", "global:ops", {
      appearance: prefs.value.appearance,
      textSize: prefs.value.textSize,
    });

    // Unrelated preference (sidebarWidth) must not trigger SetBoardWindowPrefs.
    setPref("sidebarWidth", 280);
    expect(setPrefs).not.toHaveBeenCalled();

    setPref("appearance", "dark");
    expect(setPrefs).toHaveBeenCalledWith({ appearance: "dark", textSize: prefs.value.textSize });

    dispose();
    expect(canOpenBoardWindow()).toBe(false);
    setPref("appearance", "system");
  });

  test("installDesktopBoardWindows hides popout button on non-macOS (board_windows falsy)", async () => {
    window.runtime = { EventsOn: () => () => {} };
    window.go = {
      main: {
        App: {
          Home: vi.fn().mockResolvedValue({ home: "/tmp/h", generation: 1 }),
          Board: vi.fn().mockResolvedValue({ generation: 1, profile_id: "default", data: { scope: "global:ops", title: "Ops", html: "<p>x</p>", revision: 1 } }),
        },
      },
    };
    adopt(1);

    const dispose = installDesktopBoardWindows();
    await flush();
    expect(canOpenBoardWindow()).toBe(false);

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardFrame profileId="default" scope="global:ops" empty="empty" />, root!);
    });
    await flush();

    expect(root.querySelector(".board-popout")).toBeNull();
    dispose();
  });

  test("installBoardWindowBridge exposes only the 9 board methods, routes RPC/events/prefs, and BoardWindow reconnects", async () => {
    const posted: string[] = [];
    window.webkit = { messageHandlers: { external: { postMessage: (m: string) => posted.push(m) } } };
    window.__steadInitialPrefs = { appearance: "dark", textSize: 16 };

    const disposeBridge = installBoardWindowBridge();
    expect(Object.keys(window.go.main.App).sort()).toEqual([
      "AnswerBoardAccess",
      "Board",
      "BoardAction",
      "BoardData",
      "BoardFiles",
      "Home",
      "OpenBoardURL",
      "Profiles",
      "SetBoardState",
      "WindowAlwaysOnTop",
    ]);
    expect(prefs.value.appearance).toBe("dark");
    expect(prefs.value.textSize).toBe(16);

    // Live pref update from Go.
    window.__steadBoardPrefs?.({ appearance: "light", textSize: 15 });
    expect(prefs.value.appearance).toBe("light");
    expect(prefs.value.textSize).toBe(15);

    // RPC round-trip + BoardWindow reconnect on daemon restart.
    let boardCalls = 0;
    const replyAll = () => {
      while (posted.length > 0) {
        const req = JSON.parse(posted.shift()!);
        if (req.method === "Home") {
          window.__steadBoardReply?.(req.id, true, { home: "/tmp/h", generation: 1 });
        } else if (req.method === "Profiles") {
          window.__steadBoardReply?.(req.id, true, { generation: 1, profile_id: "", data: { profiles: [{ id: "default" }] } });
        } else if (req.method === "Board") {
          boardCalls++;
          window.__steadBoardReply?.(req.id, true, {
            generation: 1,
            profile_id: "default",
            data: { scope: "global:ops", title: "Ops", html: "<p>hi</p>", revision: boardCalls },
          });
        }
      }
    };

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} />, root!);
    });
    for (let i = 0; i < 6; i++) {
      await flush(1);
      replyAll();
    }
    await flush(2);
    expect(boardCalls).toBe(1);

    // Daemon restart delivers state:"connected" -> BoardWindow reloads the board.
    window.__steadBoardEvent?.({ generation: 1, state: "connected" });
    for (let i = 0; i < 4; i++) {
      await flush(1);
      replyAll();
    }
    await flush(2);
    expect(boardCalls).toBe(2);

    // Oversized RPC is rejected on the page side without calling postMessage.
    const beforePost = posted.length;
    await expect(window.go.main.App.SetBoardState("default", "global:ops", 1, { big: "x".repeat(maxBoardRPCBytes) })).rejects.toContain("request too large");
    expect(posted.length).toBe(beforePost);

    disposeBridge();
    setPref("appearance", "system");
    setPref("textSize", 14);
  });

  test("OpenBoardWindow failure is announced instead of swallowed", async () => {
    announcement.value = "";
    window.runtime = { EventsOn: () => () => {} };
    window.go = {
      main: {
        App: {
          Home: vi.fn().mockResolvedValue({ home: "/tmp/h", generation: 1, board_windows: true }),
          Board: vi.fn().mockResolvedValue({ generation: 1, profile_id: "default", data: { scope: "global:ops", title: "Ops", html: "<p>x</p>", revision: 1 } }),
          OpenBoardWindow: vi.fn().mockRejectedValue(JSON.stringify({ code: "invalid_request", message: "board window failed", retryable: false })),
          SetBoardWindowPrefs: vi.fn().mockResolvedValue(undefined),
        },
      },
    };
    adopt(1);

    const dispose = installDesktopBoardWindows();
    await flush();
    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardFrame profileId="default" scope="global:ops" empty="empty" />, root!);
    });
    await flush();

    root.querySelector<HTMLButtonElement>(".board-popout")!.click();
    await flush();
    expect(announcement.value).toContain("board window failed");
    dispose();
  });

  test("board window bridge uses fresh IDs on reload, shows Keep-on-top pin only with WindowAlwaysOnTop, and flushes pending state once on pagehide", async () => {
    const posted1: string[] = [];
    window.webkit = { messageHandlers: { external: { postMessage: (m: string) => posted1.push(m) } } };
    const d1 = installBoardWindowBridge();
    void window.go.main.App.Home().catch(() => {});
    const id1 = JSON.parse(posted1[0]).id;
    d1();

    const posted2: string[] = [];
    window.webkit = { messageHandlers: { external: { postMessage: (m: string) => posted2.push(m) } } };
    const d2 = installBoardWindowBridge();
    void window.go.main.App.Home().catch(() => {});
    const id2 = JSON.parse(posted2[0]).id;
    expect(id2).not.toBe(id1);
    d2();

    // Keep on top pin button: reads initial true state after reload and toggles to false.
    let alwaysOnTop = true;
    const setBoardState = vi.fn().mockResolvedValue({ generation: 1, profile_id: "default", data: {} });
    window.runtime = { EventsOn: () => () => {} };
    window.go = {
      main: {
        App: {
          Home: vi.fn().mockResolvedValue({ home: "connected", generation: 1 }),
          Profiles: vi.fn().mockResolvedValue({ generation: 1, profile_id: "", data: { profiles: [{ id: "default" }] } }),
          Board: vi.fn().mockResolvedValue({ generation: 1, profile_id: "default", data: { scope: "global:ops", title: "Ops", html: "<p>x</p>", revision: 2 } }),
          SetBoardState: setBoardState,
          WindowAlwaysOnTop: vi.fn().mockImplementation((next?: boolean) => {
            if (typeof next === "boolean") alwaysOnTop = next;
            return Promise.resolve(alwaysOnTop);
          }),
        },
      },
    };
    adopt(1);

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} allowPin />, root!);
    });
    await flush(5);

    const pin = root.querySelector<HTMLButtonElement>(".board-window-pin");
    expect(pin).not.toBeNull();
    expect(pin!.getAttribute("aria-pressed")).toBe("true");
    expect(pin!.getAttribute("aria-label")).toBe("Stop keeping on top");

    pin!.click();
    await flush(3);
    expect(pin!.getAttribute("aria-pressed")).toBe("false");
    expect(pin!.getAttribute("aria-label")).toBe("Keep on top");

    // Pending state flushes once on pagehide and is not repeated on a second flush.
    const iframe = root.querySelector<HTMLIFrameElement>("iframe.board-frame")!;
    window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { done: true } }, source: iframe.contentWindow }));
    expect(setBoardState).not.toHaveBeenCalled();
    window.dispatchEvent(new Event("pagehide"));
    window.dispatchEvent(new Event("pagehide"));
    await flush(2);
    expect(setBoardState).toHaveBeenCalledTimes(1);
    expect(setBoardState).toHaveBeenCalledWith("default", "global:ops", 2, { done: true });

    // Without WindowAlwaysOnTop (web page), pin button is absent.
    delete window.go.main.App.WindowAlwaysOnTop;
    await act(async () => {
      render(null, root!);
      render(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} />, root!);
    });
    await flush(5);
    expect(root.querySelector(".board-window-pin")).toBeNull();
  });

  test("real createWebHost Proxy does not show Keep-on-top pin in browser BoardWindow", async () => {
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/v1/info")) {
        return Promise.resolve(new Response(JSON.stringify({ home: "/tmp/h", capabilities: [] }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      if (url.includes("/v1/profiles") && !url.includes("/boards/")) {
        return Promise.resolve(new Response(JSON.stringify({ profiles: [{ id: "default" }] }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      if (url.includes("/boards/")) {
        return Promise.resolve(new Response(JSON.stringify({ scope: "global:ops", title: "Ops", html: "<p>web</p>", revision: 1 }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });
    const host = createWebHost({ fetch: fetchMock as unknown as typeof fetch, EventSource: vi.fn() as unknown as typeof EventSource, login: vi.fn(), open: vi.fn(), download: vi.fn(), pickFiles: vi.fn(), prompt: vi.fn() });
    window.go = { main: { App: host.App as unknown as Record<string, (...args: unknown[]) => Promise<unknown>> } };
    window.runtime = host.runtime;
    // Proxy returns a function for WindowAlwaysOnTop, yet BoardWindow (default allowPin=false) hides the pin.
    expect(typeof window.go.main.App.WindowAlwaysOnTop).toBe("function");

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} />, root!);
    });
    await flush(6);
    expect(root.querySelector("iframe.board-frame")).not.toBeNull();
    expect(root.querySelector(".board-window-pin")).toBeNull();
  });

  test.each([
    "tick in A, B shows it and a later tick in B keeps both without bounce",
    "own save makes no restart (iframe identical)",
    "quick ticks in A with slow read answers (older read never restarts)",
    "edit in B in flight while A saves (B waits then reconciles)",
    "focus in B defers restart until focus leaves B",
    "disconnect of B, tick in A, reconnect of B",
    "self-saving document at startup: one edit in A restarts B once, no save by B, A never restarts",
    "stream of 20 states in A: B restarts once after calm, then owner edits in B and it saves",
    "refused save preserves edit across data push and reconnect, then successful save re-enables sync",
  ])("two-frame board.state sync: %s", async (scenario) => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
    const tickFlush = async (n = 4) => {
      for (let i = 0; i < n; i++) {
        await act(async () => {
          vi.advanceTimersByTime(1);
          await Promise.resolve();
        });
      }
    };
    let storedState: Record<string, unknown> = {};
    let readResolvers: Array<() => void> = [];
    let holdReads = false;
    let holdNextSave = false;
    let failNextSave = false;
    let releaseSave: (() => void) | null = null;
    let saveCalls = 0;
    const listeners = new Set<(env: unknown) => void>();

    const emitEvent = (env: unknown) => {
      listeners.forEach((cb) => cb(env));
    };

    const gen = Math.max(1, generation.value) + 1;
    adopt(gen);
    const makeBoardReply = () => ({
      generation: gen,
      profile_id: "default",
      data: {
        scope: "global:ops",
        title: "Ops",
        html: "<p>checklist</p>",
        revision: 3,
        state: structuredClone(storedState),
      },
    });

    window.runtime = {
      EventsOn(_name: string, cb: (env: unknown) => void) {
        listeners.add(cb);
        return () => listeners.delete(cb);
      },
    };
    const unsubBoard = window.runtime.EventsOn("stead:update", (env) => boardEnvelope(env as Parameters<typeof boardEnvelope>[0]));

    window.go = {
      main: {
        App: {
          Board: vi.fn().mockImplementation(() => {
            const snap = makeBoardReply();
            if (!holdReads) return Promise.resolve(snap);
            return new Promise((resolve) => {
              readResolvers.push(() => resolve(snap));
            });
          }),
          SetBoardState: vi.fn().mockImplementation((_p: string, _s: string, _r: number, st: Record<string, unknown>) => {
            saveCalls++;
            if (failNextSave) {
              failNextSave = false;
              return Promise.reject(JSON.stringify({ code: "unavailable", message: "offline", retryable: true }));
            }
            const finish = () => {
              storedState = structuredClone(st);
              emitEvent({ generation: gen, profile_id: "default", event: { kind: "board.state", profile_id: "default", payload: { scope: "global:ops" } } });
            };
            if (holdNextSave) {
              holdNextSave = false;
              return new Promise((resolve) => {
                releaseSave = () => {
                  finish();
                  resolve({ generation: gen, profile_id: "default", data: {} });
                };
              });
            }
            finish();
            return Promise.resolve({ generation: gen, profile_id: "default", data: {} });
          }),
        },
      },
    };

    root = document.createElement("div");
    document.body.appendChild(root);
    await act(async () => {
      render(
        <div>
          <div data-frame="A">
            <BoardFrame profileId="default" scope="global:ops" empty="empty" />
          </div>
          <div data-frame="B">
            <BoardFrame profileId="default" scope="global:ops" empty="empty" standalone />
          </div>
        </div>,
        root!,
      );
    });
    await tickFlush(6);

    const frameEl = (which: "A" | "B") => root!.querySelector<HTMLIFrameElement>(`[data-frame="${which}"] iframe.board-frame`)!;
    const ready = (el: HTMLIFrameElement) => {
      const renderedDocs: string[] = [];
      const cw = el.contentWindow!;
      vi.spyOn(cw, "postMessage").mockImplementation((msg: { type?: string; doc?: string }) => {
        if (msg?.type === "render" && msg.doc) renderedDocs.push(msg.doc);
      });
      window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "ready" }, source: cw }));
      return renderedDocs;
    };

    const docsA = ready(frameEl("A"));
    const docsB = ready(frameEl("B"));
    const initialA = frameEl("A");
    const initialB = frameEl("B");
    expect(docsA.length).toBe(1);
    expect(docsB.length).toBe(1);

    try {
      if (scenario === "tick in A, B shows it and a later tick in B keeps both without bounce") {
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: true } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        // B restarted with a:true after calm and did NOT send a bounce save.
        expect(frameEl("B")).not.toBe(initialB);
        const docsB2 = ready(frameEl("B"));
        expect(docsB2[0]).toContain('"a":true');
        expect(saveCalls).toBe(1);
        // Owner works in follower B (editing() true) -> B saves {a: true, b: true}.
        const activeEl = vi.spyOn(document, "activeElement", "get").mockReturnValue(frameEl("B"));
        const hasFocus = vi.spyOn(document, "hasFocus").mockReturnValue(true);
        try {
          window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: true, b: true } }, source: frameEl("B").contentWindow }));
          vi.advanceTimersByTime(500);
          await tickFlush(4);
          expect(storedState).toEqual({ a: true, b: true });
        } finally {
          activeEl.mockRestore();
          hasFocus.mockRestore();
        }
      } else if (scenario === "own save makes no restart (iframe identical)") {
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: true } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        expect(frameEl("A")).toBe(initialA);
      } else if (scenario === "quick ticks in A with slow read answers (older read never restarts)") {
        holdReads = true;
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: 1 } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(2);
        const oldResolvers = readResolvers.splice(0);
        // Second quick tick before old read resolves.
        holdReads = false;
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: 2 } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        const afterSecondA = frameEl("A");
        const afterSecondB = frameEl("B");
        // Now resolve the stale first reads -> must be ignored (no restart!).
        oldResolvers.forEach((fn) => fn());
        vi.advanceTimersByTime(2600);
        await tickFlush(4);
        expect(frameEl("A")).toBe(afterSecondA);
        expect(frameEl("B")).toBe(afterSecondB);
      } else if (scenario === "edit in B in flight while A saves (B waits then reconciles)") {
        // Start an in-flight save from B.
        holdNextSave = true;
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { b: true } }, source: frameEl("B").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(2);
        // While B's save is in flight, A saves {a: true}.
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: true } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(4);
        // B must NOT restart while its save is in flight.
        expect(frameEl("B")).toBe(initialB);
        // Release B's save; afterwards B re-reads and settles cleanly.
        releaseSave!();
        await tickFlush(6);
        expect(storedState).toEqual({ b: true });
      } else if (scenario === "focus in B defers restart until focus leaves B") {
        let focused = true;
        const activeElement = vi.spyOn(document, "activeElement", "get").mockReturnValue(initialB);
        const hasFocus = vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
        try {
          window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { a: true } }, source: frameEl("A").contentWindow }));
          vi.advanceTimersByTime(500);
          await tickFlush(6);
          // Focused B does NOT restart yet.
          expect(frameEl("B")).toBe(initialB);
          vi.advanceTimersByTime(2000);
          await tickFlush(6);
          expect(frameEl("B")).toBe(initialB);
          // The owner goes to another window: the frame stays the active element of this page, and no event comes.
          focused = false;
          vi.advanceTimersByTime(500);
          await tickFlush(6);
          expect(frameEl("B")).not.toBe(initialB);
          const docsB2 = ready(frameEl("B"));
          expect(docsB2[0]).toContain('"a":true');
        } finally {
          activeElement.mockRestore();
          hasFocus.mockRestore();
        }
      } else if (scenario === "disconnect of B, tick in A, reconnect of B") {
        // Simulate B missing the board.state event while disconnected: update storedState directly, then emit state:"connected".
        storedState = { a: true };
        emitEvent({ generation: gen, state: "connected" });
        await tickFlush(6);
        vi.advanceTimersByTime(600);
        await tickFlush(6);
        expect(frameEl("B")).not.toBe(initialB);
        const docsB2 = ready(frameEl("B"));
        expect(docsB2[0]).toContain('"a":true');
      } else if (scenario === "self-saving document at startup: one edit in A restarts B once, no save by B, A never restarts") {
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { boot: 1 } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        const restartedB = frameEl("B");
        expect(restartedB).not.toBe(initialB);
        ready(restartedB);
        // Self-saving document writes a new value at startup while unfocused (follower ignores it).
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { boot: 2 } }, source: restartedB.contentWindow }));
        vi.advanceTimersByTime(3000);
        await tickFlush(6);
        expect(saveCalls).toBe(1);
        expect(frameEl("B")).toBe(restartedB);
        expect(frameEl("A")).toBe(initialA);
      } else if (scenario === "stream of 20 states in A: B restarts once after calm, then owner edits in B and it saves") {
        let bRestarts = 0;
        let lastB = initialB;
        for (let i = 1; i <= 20; i++) {
          window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { step: i } }, source: frameEl("A").contentWindow }));
          vi.advanceTimersByTime(500);
          await tickFlush(3);
          if (frameEl("B") !== lastB) {
            bRestarts++;
            lastB = frameEl("B");
          }
        }
        // During the continuous stream, B did not restart yet.
        expect(bRestarts).toBe(0);
        // After 2 s of calm, B restarts exactly once with step: 20.
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        expect(frameEl("B")).not.toBe(initialB);
        const docsB2 = ready(frameEl("B"));
        expect(docsB2[0]).toContain('"step":20');
        // A choice in the following copy: the send takes the focus out of the frame, and the template saves the choice on the answer.
        const activation = Object.getOwnPropertyDescriptor(navigator, "userActivation");
        Object.defineProperty(navigator, "userActivation", { value: { isActive: true }, configurable: true });
        (window.go.main.App as Record<string, unknown>).BoardAction = vi.fn(() => Promise.resolve({ generation: gen, profile_id: "default", data: { status: "accepted" } }));
        const focusB = vi.spyOn(document, "activeElement", "get").mockReturnValue(frameEl("B"));
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "send", label: "Go", payload: {} }, source: frameEl("B").contentWindow }));
        focusB.mockRestore();
        await tickFlush(4);
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { step: 20, choice: "x" } }, source: frameEl("B").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(4);
        expect(storedState).toEqual({ step: 20, choice: "x" });
        if (activation) Object.defineProperty(navigator, "userActivation", activation);
        else delete (navigator as unknown as Record<string, unknown>).userActivation;
        // Owner then works in B -> B saves.
        const activeEl = vi.spyOn(document, "activeElement", "get").mockReturnValue(frameEl("B"));
        const hasFocus = vi.spyOn(document, "hasFocus").mockReturnValue(true);
        try {
          window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { step: 20, owner: true } }, source: frameEl("B").contentWindow }));
          vi.advanceTimersByTime(500);
          await tickFlush(4);
          expect(storedState).toEqual({ step: 20, owner: true });
        } finally {
          activeEl.mockRestore();
          hasFocus.mockRestore();
        }
      } else if (scenario === "refused save preserves edit across data push and reconnect, then successful save re-enables sync") {
        // Save from B is refused (offline).
        failNextSave = true;
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { draft: 1 } }, source: frameEl("B").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        // Data push (board.changed at same revision) and reconnect must NOT revert B's unsaved iframe.
        emitEvent({ generation: gen, profile_id: "default", event: { kind: "board.changed", profile_id: "default", payload: { scope: "global:ops" } } });
        emitEvent({ generation: gen, state: "connected" });
        await tickFlush(6);
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        expect(frameEl("B")).toBe(initialB);
        // A later save from B succeeds -> clears unsaved flag.
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { draft: 2 } }, source: frameEl("B").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        // Now an edit from A restarts B after calm.
        window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "state", state: { draft: 2, fromA: true } }, source: frameEl("A").contentWindow }));
        vi.advanceTimersByTime(500);
        await tickFlush(6);
        vi.advanceTimersByTime(2600);
        await tickFlush(6);
        expect(frameEl("B")).not.toBe(initialB);
        const docsB2 = ready(frameEl("B"));
        expect(docsB2[0]).toContain('"fromA":true');
      }
    } finally {
      unsubBoard();
      vi.useRealTimers();
    }
  });
});
