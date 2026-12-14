// The board view: board.html in a sandboxed iframe (no same origin, own CSP
// without network) that writes the board document once it is ready, and the
// parent half of the SteadBoard bridge. Data updates reach the shown document by
// message (SteadBoard.onData), never by rewriting it, so a running board keeps its
// state, selection and inputs.
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { isStale, requestID } from "../bridge/wails";
import { announce } from "../shell/state";
import { relative } from "../shell/time";
import { IconButton } from "../ui/Button";
import { Spinner } from "../ui/labels";
import { readBoard, readBoardData, saveBoardState, sendBoardAction, type Board, type BoardSource } from "./api";
import { dataFeed, type DataFeed } from "./data";
import { boardDocument, boardPageURL, boardSandbox } from "./document";
import { activationGuard, boardTick, markSeen } from "./state";

/** State saves from one board are coalesced to one per interval (trailing). */
export const stateSaveMs = 500;

const scheme = (): "light" | "dark" | "" => {
  const theme = document.documentElement.dataset.theme;
  return theme === "light" || theme === "dark" ? theme : "";
};

/** userActive reads the page's transient activation; a click or key inside a child frame sets it too (Chrome, WebKit). */
const userActive = () => (navigator as Navigator & { userActivation?: { isActive: boolean } }).userActivation?.isActive === true;

const visible = () => document.visibilityState !== "hidden";

/** Freshness: the newest source update, any running source and every source error. */
function Sources({ sources }: { sources: Record<string, BoardSource> }) {
  const list = Object.entries(sources);
  const newest = list.map(([, s]) => s.updated_at ?? "").sort().at(-1);
  const errors = list.filter(([, s]) => s.error);
  return (
    <>
      {list.some(([, s]) => s.running) && <Spinner />}
      {newest && <span class="board-fresh">data {relative(newest)}</span>}
      {errors.map(([alias, s]) => (
        <span key={alias} class="board-source-err" role="status">
          {alias === "$" ? s.error : `${alias}: ${s.error}`}
        </span>
      ))}
    </>
  );
}

export function BoardFrame({ profileId, scope, empty }: { profileId: string; scope: string; empty: string }) {
  const tick = boardTick(profileId, scope);
  const [board, setBoard] = useState<Board | null>(null);
  const [error, setError] = useState("");
  const [dataError, setDataError] = useState("");
  const [sources, setSources] = useState<Record<string, BoardSource>>({});
  const [reload, setReload] = useState(0);
  const [mount, setMount] = useState(0);
  const frame = useRef<HTMLIFrameElement>(null);
  const host = useRef<HTMLDivElement>(null);
  const current = useRef<Board | null>(null);
  const rendered = useRef(false);
  /** The newest data of the shown revision. */
  const latest = useRef<{ revision: number; version: string; data: unknown }>({ revision: 0, version: "", data: undefined });
  const feed = useRef<DataFeed | null>(null);
  current.current = board;

  useEffect(() => {
    let live = true;
    readBoard(profileId, scope).then(
      (b) => live && (setBoard(b), setError("")),
      (e) => live && !isStale(e) && setError(e?.message ?? String(e)),
    );
    markSeen(profileId, scope);
    return () => {
      live = false;
    };
  }, [profileId, scope, tick, reload]);

  const revision = board?.revision ?? 0;
  const shown = !!revision && !!(board?.html || board?.template);
  useEffect(() => {
    if (!shown) {
      return;
    }
    latest.current = { revision, version: "", data: undefined };
    setSources({});
    setDataError("");
    const f = dataFeed(
      (force) => readBoardData(profileId, scope, revision, force),
      (d) => {
        setDataError("");
        setSources((prev) => (JSON.stringify(prev) === JSON.stringify(d.sources ?? {}) ? prev : (d.sources ?? {})));
        if (d.data === undefined || d.version === latest.current.version) {
          return;
        }
        latest.current = { ...latest.current, version: d.version, data: d.data };
        if (rendered.current) {
          frame.current?.contentWindow?.postMessage({ steadBoard: 1, type: "data", data: d.data }, "*");
        }
      },
      (err) => {
        const e = err as { code?: string; message?: string };
        if (e?.code === "conflict") setReload((n) => n + 1);
        else if (!isStale(e)) setDataError(e?.message ?? String(err));
      },
    );
    feed.current = f;
    const follow = () => {
      f.poll(!!current.current?.live && visible());
      if (visible()) f.request();
    };
    follow();
    document.addEventListener("visibilitychange", follow);
    return () => {
      document.removeEventListener("visibilitychange", follow);
      f.stop();
      feed.current = null;
    };
  }, [profileId, scope, revision, shown]);

  // A board.changed of the shown revision may be a data push or a new live flag.
  const seenTick = useRef(tick);
  useEffect(() => {
    feed.current?.poll(!!board?.live && visible());
    // A hidden page asks when it is shown again (visibilitychange).
    if (tick !== seenTick.current) {
      seenTick.current = tick;
      if (visible()) feed.current?.request();
    }
  }, [tick, board?.live]);

  // A layout effect installs the bridge of a new frame at commit. A plain effect runs after the next animation
  // frame (late in a hidden window, and after a cached board.html is ready in WebKit); the frame's "ready" then
  // reached the previous bridge, which had already rendered, and the board stayed on the blank loader.
  useLayoutEffect(() => {
    rendered.current = false;
    const guard = activationGuard();
    let pending: unknown;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const reply = (message: Record<string, unknown>) => frame.current?.contentWindow?.postMessage({ steadBoard: 1, ...message }, "*");
    const save = () => {
      timer = undefined;
      // A conflict means the board was rewritten; its old state is obsolete, not lost work.
      saveBoardState(profileId, scope, revision, pending).catch((err) => err?.code !== "conflict" && announce(`Board state not saved: ${err?.message ?? err}`));
    };
    const onMessage = (e: MessageEvent) => {
      if (!frame.current || e.source !== frame.current.contentWindow || e.data?.steadBoard !== 1) {
        return;
      }
      if (e.data.type === "ready") {
        if (!rendered.current && current.current) {
          rendered.current = true;
          const fresh = latest.current.revision === revision && latest.current.version !== "";
          reply({ type: "render", doc: boardDocument(fresh ? { ...current.current, data: latest.current.data } : current.current, scheme()) });
        }
      } else if (e.data.type === "left") {
        // The frame navigated away from the board document: replace it with a fresh board.
        setMount((n) => n + 1);
      } else if (e.data.type === "state") {
        pending = e.data.state;
        timer ??= setTimeout(save, stateSaveMs);
      } else if (e.data.type === "send") {
        // Only an owner click or key inside this board counts: the page is activated and focus is in this frame.
        const refused = guard.allow(userActive() && document.activeElement === frame.current);
        // Focus leaves the board after a send so a later one needs another click or key there;
        // never take focus from elsewhere (the composer) for an unsolicited send.
        if (document.activeElement === frame.current) {
          host.current?.focus();
        }
        if (refused) {
          reply({ type: "rejected", reason: refused });
          return;
        }
        const label = String(e.data.label ?? "Action").slice(0, 200);
        sendBoardAction(profileId, scope, requestID(), revision, label, e.data.payload ?? {}).then(
          () => (reply({ type: "sent" }), announce(`Board: ${label} sent`)),
          (err) => reply({ type: "rejected", reason: err?.message ?? String(err) }),
        );
      }
    };
    // Load 1 is board.html and load 2 the written board document (Chrome and WebKit); a later
    // load is a navigation of the frame away from the board (pagehide does not reach the parent in Chrome).
    let loads = 0;
    const onLoad = () => ++loads > 2 && setMount((n) => n + 1);
    const el = frame.current;
    el?.addEventListener("load", onLoad);
    window.addEventListener("message", onMessage);
    return () => {
      el?.removeEventListener("load", onLoad);
      window.removeEventListener("message", onMessage);
      if (timer) {
        clearTimeout(timer);
        save();
      }
    };
  }, [profileId, scope, revision, mount]);

  if (error) {
    return <p class="board-note err">{error}</p>;
  }
  if (!board) {
    return <p class="board-note">Loading board…</p>;
  }
  if (!shown) {
    return <p class="board-note board-empty">{empty}</p>;
  }
  return (
    <div class="board-host" ref={host} tabIndex={-1} data-revision={board.revision}>
      <div class="board-meta t3">
        <b class="board-title">{board.title || board.name || "Untitled board"}</b>
        <span>
          revision {board.revision}
          {board.updated_at ? ` · ${relative(board.updated_at)}` : ""}
        </span>
        <Sources sources={sources} />
        {dataError && (
          <span class="board-source-err" role="status">
            {dataError}
          </span>
        )}
        <IconButton icon="refresh" label="Refresh data" dense class="board-refresh" onClick={() => feed.current?.request(true)} />
      </div>
      <iframe key={`${profileId}\n${scope}\n${board.revision}\n${mount}`} ref={frame} class="board-frame" title={board.title || board.name || "Board"} sandbox={boardSandbox} src={boardPageURL} />
    </div>
  );
}
