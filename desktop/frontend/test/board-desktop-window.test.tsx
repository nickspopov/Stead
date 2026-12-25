import { afterEach, describe, expect, test, vi } from "vitest";
import { render } from "preact";
import { act } from "preact/test-utils";
import { installDesktopBoardWindows } from "../src/board/desktop-opener";
import { installBoardWindowBridge, maxBoardRPCBytes } from "../src/board/desktop-window";
import { announcement } from "../src/shell/state";
import { BoardFrame } from "../src/board/frame";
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
});
