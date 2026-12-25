import { afterEach, describe, expect, test, vi } from "vitest";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installDesktopBoardWindows } from "../src/board/desktop-opener";
import { installBoardWindowBridge, maxBoardRPCBytes } from "../src/board/desktop-window";
import { announcement } from "../src/shell/state";
import { BoardFrame } from "../src/board/frame";
import { boardRuntime } from "../src/board/runtime";
import { BoardWindow, canOpenBoardWindow, parseBoardWindow, setOpenBoardWindow } from "../src/board/window";
import { adopt } from "../src/bridge/events";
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
      render(<BoardWindow target={parseBoardWindow("?board=global:ops&profile=default")!} />, root!);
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

  test("boardRuntime coalesces 50ms bursts, flushes pending state before send, and answers drain with state then drained", async () => {
    vi.useFakeTimers();
    const posted: Record<string, unknown>[] = [];
    const origParent = Object.getOwnPropertyDescriptor(window, "parent");
    Object.defineProperty(window, "parent", {
      configurable: true,
      value: { postMessage: (msg: Record<string, unknown>) => posted.push(msg) },
    });
    try {
      boardRuntime({ state: {}, data: {} });
      const sb = (window as unknown as { SteadBoard: { state: { set(v: unknown): void }; send(p: unknown, o?: { label?: string }): void } }).SteadBoard;

      // Burst of 20 updates -> only 1 state post after 50ms with newest value.
      for (let i = 1; i <= 20; i++) sb.state.set({ n: i });
      expect(posted.filter((m) => m.type === "state")).toHaveLength(0);
      vi.advanceTimersByTime(50);
      expect(posted.filter((m) => m.type === "state")).toEqual([{ steadBoard: 1, type: "state", state: { n: 20 } }]);

      // Pending state flushes immediately before send.
      posted.length = 0;
      sb.state.set({ n: 21 });
      sb.send({ ok: true }, { label: "Go" });
      expect(posted.map((m) => m.type)).toEqual(["state", "send"]);
      expect(posted[0].state).toEqual({ n: 21 });

      // Drain flushes pending state then posts drained.
      posted.length = 0;
      sb.state.set({ n: 22 });
      window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "drain" }, source: window.parent }));
      expect(posted.map((m) => m.type)).toEqual(["state", "drained"]);
      expect(posted[0].state).toEqual({ n: 22 });
    } finally {
      vi.useRealTimers();
      if (origParent) Object.defineProperty(window, "parent", origParent);
    }
  });
});
