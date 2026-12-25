// Bridge for a standalone macOS board window (board-window.html): exposes only
// the nine methods that BoardWindow and BoardFrame call over WKScriptMessageHandler
// ("external") and forwards daemon update envelopes and visual preferences from Go.
import type { BoardWindowPrefs, Envelope } from "../bridge/types";
import { applyExternalPrefs } from "../state/prefs";
import { bootBoardWindow, parseBoardWindow } from "./window";

interface PendingCall {
  resolve: (value: unknown) => void;
  reject: (reason: unknown) => void;
}

declare global {
  interface Window {
    webkit?: { messageHandlers?: { external?: { postMessage(msg: string): void } } };
    __steadInitialPrefs?: Partial<BoardWindowPrefs>;
    __steadBoardReply?: (id: number, ok: boolean, payload: unknown) => void;
    __steadBoardEvent?: (envelope: Envelope) => void;
    __steadBoardPrefs?: (prefs: Partial<BoardWindowPrefs>) => void;
  }
}

const allowedMethods = [
  "Home",
  "Profiles",
  "Board",
  "BoardData",
  "SetBoardState",
  "BoardAction",
  "BoardFiles",
  "AnswerBoardAccess",
  "OpenBoardURL",
] as const;

export function installBoardWindowBridge(): () => void {
  let nextId = 1;
  const pending = new Map<number, PendingCall>();
  const listeners = new Set<(envelope: Envelope) => void>();

  const call = (method: string, args: unknown[]): Promise<unknown> =>
    new Promise((resolve, reject) => {
      const handler = window.webkit?.messageHandlers?.external;
      if (!handler) {
        reject(JSON.stringify({ code: "unavailable", message: "board window bridge unavailable", retryable: false }));
        return;
      }
      const id = nextId++;
      pending.set(id, { resolve, reject });
      handler.postMessage(JSON.stringify({ id, method, args }));
    });

  const app: Record<string, (...args: unknown[]) => Promise<unknown>> = {};
  for (const name of allowedMethods) {
    app[name] = (...args: unknown[]) => call(name, args);
  }
  window.go = { main: { App: app } };
  window.runtime = {
    EventsOn(_name: string, cb: (data: Envelope) => void) {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
  };

  window.__steadBoardReply = (id: number, ok: boolean, payload: unknown) => {
    const entry = pending.get(id);
    if (!entry) return;
    pending.delete(id);
    if (ok) entry.resolve(payload);
    else entry.reject(payload);
  };

  window.__steadBoardEvent = (envelope: Envelope) => {
    listeners.forEach((cb) => cb(envelope));
  };

  window.__steadBoardPrefs = (next: Partial<BoardWindowPrefs>) => {
    applyExternalPrefs(next);
  };

  if (window.__steadInitialPrefs) {
    applyExternalPrefs(window.__steadInitialPrefs);
  }

  return () => {
    pending.clear();
    listeners.clear();
    delete window.__steadBoardReply;
    delete window.__steadBoardEvent;
    delete window.__steadBoardPrefs;
  };
}

export function bootDesktopBoardWindow(root: HTMLElement, search: string = window.location.search): () => void {
  const disposeBridge = installBoardWindowBridge();
  const target = parseBoardWindow(search) ?? { scope: "", profile: "", error: "This board address is not valid." };
  const disposeView = bootBoardWindow(root, target);
  return () => {
    disposeView();
    disposeBridge();
  };
}
