// Standalone board window (web and macOS desktop): opens a single board via
// ?board=SCOPE&profile=ID without sidebar or board list, keeping its sandbox,
// live data updates and actions.
import "../ui/tokens.css";
import "../ui/base.css";
import "../ui/shell.css";
import "../ui/board.css";
import { signal } from "@preact/signals";
import { render } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import { adopt, onUpdate } from "../bridge/events";
import * as bridge from "../bridge/wails";
import { NoticeBar } from "../shell/notice";
import { announce, announcement } from "../shell/state";
import { applyPrefs } from "../state/prefs";
import { EmptyState } from "../ui/EmptyState";
import { globalScope } from "./api";
import { BoardFrame } from "./frame";
import { boardEnvelope, boardReconnect } from "./state";

export type BoardWindowOpener = (profileId: string, scope: string) => void;

const boardWindowHost = signal<BoardWindowOpener | null>(null);

export function setOpenBoardWindow(fn: BoardWindowOpener | null): void {
  boardWindowHost.value = fn;
}

export const canOpenBoardWindow = (): boolean => boardWindowHost.value !== null;

/** openBoardWindow opens a single board in its own window; installed by the web or macOS desktop entry. */
export function openBoardWindow(profileId: string, scope: string): void {
  boardWindowHost.value?.(profileId, scope);
}

const boardSlugRe = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export function isValidBoardScope(scope: string): boolean {
  return scope === globalScope || (scope.startsWith(`${globalScope}:`) && boardSlugRe.test(scope.slice(globalScope.length + 1)));
}

export function boardWindowURL(profileId: string, scope: string, base: string = window.location.href): string {
  const url = new URL(base);
  url.search = "";
  url.hash = "";
  url.searchParams.set("board", scope);
  url.searchParams.set("profile", profileId);
  return url.toString();
}

export interface BoardWindowTarget {
  scope: string;
  profile: string;
  error?: string;
}

/** parseBoardWindow returns the requested standalone board target, or null for the regular shell. */
export function parseBoardWindow(search: string): BoardWindowTarget | null {
  const params = new URLSearchParams(search);
  if (!params.has("board")) {
    return null;
  }
  const scope = (params.get("board") ?? "").trim();
  const profile = (params.get("profile") ?? "").trim();
  if (!isValidBoardScope(scope)) {
    return { scope, profile, error: "This board address is not valid." };
  }
  if (!profile) {
    return { scope, profile, error: "This board address is missing an agent profile." };
  }
  return { scope, profile };
}

export function BoardWindow({ target, allowPin = false }: { target: BoardWindowTarget; allowPin?: boolean }) {
  const [status, setStatus] = useState<"checking" | "ready" | "error">(target.error ? "error" : "checking");
  const [message, setMessage] = useState(target.error ?? "");
  const hasAlwaysOnTop = allowPin;
  const [pinned, setPinned] = useState(false);
  useEffect(() => onUpdate(boardEnvelope), []);

  useEffect(() => {
    if (!hasAlwaysOnTop) return;
    let live = true;
    void window.go.main.App.WindowAlwaysOnTop()
      .then((on) => {
        if (live) setPinned(Boolean(on));
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [hasAlwaysOnTop]);

  const pinControl = hasAlwaysOnTop
    ? {
        pinned,
        toggle: () => {
          const next = !pinned;
          void window.go.main.App.WindowAlwaysOnTop(next).then(
            (on) => setPinned(Boolean(on)),
            (err: { message?: string }) => announce(err?.message || "Could not change window pin."),
          );
        },
      }
    : undefined;
  const [retry, setRetry] = useState(0);
  const lastReconnect = useRef(boardReconnect.peek());
  const reconnect = boardReconnect.value;
  useEffect(() => {
    if (reconnect !== lastReconnect.current) {
      lastReconnect.current = reconnect;
      if (status === "error" && !target.error) {
        setRetry((n) => n + 1);
      }
    }
  }, [reconnect, status, target.error]);

  useEffect(() => {
    if (target.error) {
      setStatus("error");
      setMessage(target.error);
      return;
    }
    let live = true;
    setStatus("checking");
    setMessage("");
    bridge
      .Home()
      .then((h) => {
        if (!live) return;
        adopt(h.generation);
        if (!h.home || h.error) {
          setStatus("error");
          setMessage(h.error || "Stead is not connected.");
          return;
        }
        return bridge.Profiles().then((list) => {
          if (!live) return;
          if (!list.profiles.some((p) => p.id === target.profile)) {
            setStatus("error");
            setMessage(`Unknown agent profile "${target.profile}".`);
            return;
          }
          setStatus("ready");
        });
      })
      .catch((err) => {
        if (!live || bridge.isStale(err)) return;
        setStatus("error");
        setMessage((err as { message?: string })?.message || "Could not load this board.");
      });
    return () => {
      live = false;
    };
  }, [target.profile, target.scope, target.error, retry]);

  return (
    <main class="board-window" aria-label="Board">
      {status === "error" ? (
        <EmptyState title="Board unavailable" line={message} />
      ) : status === "checking" ? (
        <p class="board-note">Loading board…</p>
      ) : (
        <BoardFrame key={`${target.profile}\n${target.scope}`} profileId={target.profile} scope={target.scope} empty="This board was not found." standalone pinControl={pinControl} />
      )}
      <div class="sr-only" aria-live="polite" role="status">
        {announcement.value}
      </div>
      <NoticeBar />
    </main>
  );
}

/** bootBoardWindow mounts a single board without sidebar or board list; returns the disposer. */
export function bootBoardWindow(root: HTMLElement, target: BoardWindowTarget, options?: { allowPin?: boolean }): () => void {
  const disposePrefs = applyPrefs();
  render(<BoardWindow target={target} allowPin={options?.allowPin} />, root);
  return () => {
    disposePrefs();
    render(null, root);
  };
}
