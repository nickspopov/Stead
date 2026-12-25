// The board view: board.html in a sandboxed iframe (no same origin, own CSP
// without network) that writes the board document once it is ready, and the
// parent half of the SteadBoard bridge. Data updates reach the shown document by
// message (SteadBoard.onData), never by rewriting it, so a running board keeps its
// state, selection and inputs.
import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { isStale, OpenBoardURL, requestID } from "../bridge/wails";
import { announce } from "../shell/state";
import { relative } from "../shell/time";
import { IconButton } from "../ui/Button";
import { Spinner } from "../ui/labels";
import { BoardAccessControl } from "./access";
import { callBoardFiles, callBoardMedia, readBoard, readBoardData, saveBoardState, sendBoardAction, type Board, type BoardSource } from "./api";
import { dataFeed, type DataFeed } from "./data";
import { boardDocument, boardPageURL, boardSandbox } from "./document";
import { fileBridge, mediaOps } from "./files";
import { boardLinkHost, displayBoardLink, parseExternalBoardURL } from "./link";
import { activationGuard, boardRefreshFor, boardStateTick, boardTick, markSeen } from "./state";
import { canOpenBoardWindow, openBoardWindow } from "./window";

/** State saves from one board are coalesced to one per interval (trailing). */
export const stateSaveMs = 500;
/** Another copy's state restarts this frame only after no board.state arrived for this long. */
export const stateCalmMs = 2000;

/** How often a held back state of another copy of the board looks whether the owner has left this one. */
export const focusPollMs = 500;

const stateFlushers = new Set<() => Promise<void>>();
(window as Window & { __steadFlushBoardState?: () => Promise<void> }).__steadFlushBoardState = () =>
  Promise.all([...stateFlushers].map((fn) => fn())).then(() => undefined);

function canonicalState(value: unknown): string {
  const sort = (v: unknown): unknown => {
    if (Array.isArray(v)) return v.map(sort);
    if (v && typeof v === "object") {
      const out: Record<string, unknown> = {};
      for (const k of Object.keys(v as Record<string, unknown>).sort()) {
        out[k] = sort((v as Record<string, unknown>)[k]);
      }
      return out;
    }
    return v;
  };
  return JSON.stringify(sort(value && typeof value === "object" ? value : {}));
}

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

function BoardLinkBar({ url, onDismiss }: { url: string; onDismiss: () => void }) {
  const { host, rest } = displayBoardLink(url);
  const copy = () => {
    if (!navigator.clipboard?.writeText) {
      announce("Clipboard unavailable");
      return;
    }
    void navigator.clipboard.writeText(url).then(
      () => announce("Link copied"),
      () => announce("Could not copy link"),
    );
  };
  return (
    <div class="board-link-bar" role="region" aria-label="External link" onKeyDown={(e) => e.key === "Escape" && onDismiss()}>
      <span class="board-link-url" title={url}>
        <strong class="board-link-host">{host}</strong>
        {rest && <span class="board-link-path">{rest}</span>}
      </span>
      <span class="board-link-actions">
        <a class="btn sm primary board-link-open" href={url} target="_blank" rel="noopener noreferrer" referrerPolicy="no-referrer" onClick={() => setTimeout(onDismiss, 0)}>
          Open
        </a>
        <button type="button" class="btn sm board-link-copy" onClick={copy}>
          Copy
        </button>
        <button type="button" class="btn sm ghost board-link-dismiss" aria-label="Dismiss link" onClick={onDismiss}>
          ×
        </button>
      </span>
    </div>
  );
}

export interface BoardPinControl {
  pinned: boolean;
  toggle: () => void;
}

export function BoardFrame({
  profileId,
  scope,
  empty,
  leading,
  standalone = false,
  pinControl,
}: {
  profileId: string;
  scope: string;
  empty: string;
  leading?: ComponentChildren;
  standalone?: boolean;
  pinControl?: BoardPinControl;
}) {
  const tick = boardTick(profileId, scope);
  const stateTick = boardStateTick(profileId, scope);
  const refresh = boardRefreshFor(profileId);
  const boardIdentity = `${profileId}\n${scope}`;
  const [loaded, setLoaded] = useState<{ id: string; board: Board } | null>(null);
  const board = loaded?.id === boardIdentity ? loaded.board : null;
  /** Highest tick whose content (empty board or delivered data) is actually on screen for boardIdentity. */
  const [onScreen, setOnScreen] = useState<{ id: string; tick: number }>({ id: "", tick: -1 });
  const latestTick = useRef(tick);
  latestTick.current = tick;
  const noteOnScreen = (id: string, t: number) =>
    setOnScreen((prev) => (prev.id === id && prev.tick >= t ? prev : { id, tick: t }));
  const [error, setError] = useState("");
  const [dataError, setDataError] = useState("");
  const [sources, setSources] = useState<Record<string, BoardSource>>({});
  const [reload, setReload] = useState(0);
  const [stateRecheck, setStateRecheck] = useState(0);
  const [mount, setMount] = useState(0);
  const [pendingLink, setPendingLink] = useState("");
  const frame = useRef<HTMLIFrameElement>(null);
  const host = useRef<HTMLDivElement>(null);
  const current = useRef<Board | null>(null);
  const rendered = useRef(false);
  const docState = useRef<string>("");
  /** The owner works in this copy: the focus is in the frame and in this window, not only left behind in the page. */
  const editing = () => visible() && document.hasFocus() && document.activeElement === frame.current;
  const readSeq = useRef(0);
  const saveBusy = useRef({ timer: false, inFlight: 0, recheck: false });
  const deferredState = useRef<Board | null>(null);
  const follower = useRef(false);
  const unsaved = useRef(false);
  const lastStateAt = useRef(0);
  const seenStateTick = useRef(stateTick);
  if (stateTick !== seenStateTick.current) {
    seenStateTick.current = stateTick;
    lastStateAt.current = Date.now();
  }
  /** The newest data of the shown revision. */
  const latest = useRef<{ revision: number; version: string; data: unknown }>({ revision: 0, version: "", data: undefined });
  const feed = useRef<DataFeed | null>(null);
  /** The last grant seen. A newly granted folder starts the board again; a revocation leaves it (and unsaved text) as it is. */
  const grant = useRef("");
  grant.current = board?.files?.grant?.id ?? grant.current;
  current.current = board;

  useEffect(() => {
    let live = true;
    const seq = ++readSeq.current;
    const readTick = tick;
    readBoard(profileId, scope).then(
      (b) => {
        if (!live || seq !== readSeq.current) return;
        const prev = current.current;
        const sameShownRev = rendered.current && prev && prev.revision > 0 && prev.revision === b.revision && (b.html || b.template);
        if (sameShownRev) {
          const remoteState = canonicalState(b.state);
          if (remoteState !== docState.current) {
            if (saveBusy.current.timer || saveBusy.current.inFlight > 0) {
              saveBusy.current.recheck = true;
            } else if (!unsaved.current) {
              // One place (applyDeferred) decides when to restart (not editing, not unsaved, calm); an edit before restart may still win.
              deferredState.current = b;
            }
          } else {
            deferredState.current = null;
          }
        } else if (prev?.revision !== b.revision) {
          follower.current = false;
          unsaved.current = false;
          deferredState.current = null;
        }
        setLoaded({ id: boardIdentity, board: b });
        setError("");
        if (!b.revision || !(b.html || b.template)) {
          noteOnScreen(boardIdentity, readTick);
        }
      },
      (e) => {
        if (!live || seq !== readSeq.current || isStale(e)) return;
        const err = e as { code?: string; message?: string };
        if (err?.code === "not_found") setLoaded(null);
        setError(err?.message ?? String(e));
      },
    );
    return () => {
      live = false;
    };
  }, [profileId, scope, tick, stateTick, refresh, reload, stateRecheck]);

  const revision = board?.revision ?? 0;
  const shown = !!revision && !!(board?.html || board?.template);
  useEffect(() => {
    if (onScreen.id !== boardIdentity || onScreen.tick < 0) return;
    const ack = () => {
      if (visible() && (!shown || frame.current)) {
        markSeen(profileId, scope, onScreen.tick);
      }
    };
    ack();
    document.addEventListener("visibilitychange", ack);
    return () => document.removeEventListener("visibilitychange", ack);
  }, [profileId, scope, boardIdentity, onScreen, shown]);
  useEffect(() => {
    if (!shown) {
      return;
    }
    latest.current = { revision, version: "", data: undefined };
    setSources({});
    setDataError("");
    let fetchTick = latestTick.current;
    const f = dataFeed(
      (force) => {
        fetchTick = latestTick.current;
        return readBoardData(profileId, scope, revision, force);
      },
      (d) => {
        setDataError("");
        setSources((prev) => (JSON.stringify(prev) === JSON.stringify(d.sources ?? {}) ? prev : (d.sources ?? {})));
        if (d.data !== undefined && d.version !== latest.current.version) {
          latest.current = { ...latest.current, version: d.version, data: d.data };
          if (rendered.current) {
            frame.current?.contentWindow?.postMessage({ steadBoard: 1, type: "data", data: d.data }, "*");
          }
        }
        noteOnScreen(boardIdentity, fetchTick);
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

  // A board.changed or quiet reconnect/resync on the shown revision may carry a data push or live flag.
  const lastFeedTrigger = useRef({ tick, refresh });
  useEffect(() => {
    feed.current?.poll(!!board?.live && visible());
    // A hidden page asks when it is shown again (visibilitychange).
    if (tick !== lastFeedTrigger.current.tick || refresh !== lastFeedTrigger.current.refresh) {
      lastFeedTrigger.current = { tick, refresh };
      if (visible()) feed.current?.request();
    }
  }, [tick, refresh, board?.live]);

  // A layout effect installs the bridge of a new frame at commit. A plain effect runs after the next animation
  // frame (late in a hidden window, and after a cached board.html is ready in WebKit); the frame's "ready" then
  // reached the previous bridge, which had already rendered, and the board stayed on the blank loader.
  const frameMounted = shown;
  useLayoutEffect(() => {
    rendered.current = false;
    setPendingLink("");
    if (!frameMounted) {
      return;
    }
    const guard = activationGuard();
    const linkGuard = activationGuard(Date.now, 250);
    let linkPort: MessagePort | null = null;
    let renderedVersion = "";
    let pending: unknown;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let drainWaiters: (() => void)[] = [];
    const resolveDrain = () => {
      const list = drainWaiters;
      drainWaiters = [];
      list.forEach((fn) => fn());
    };
    // One port per document: an answer to a call of a replaced document has nowhere to go,
    // while the frame's window would be the same for whatever it shows next.
    let filesPort: MessagePort | null = null;
    const closePorts = () => {
      for (const port of [linkPort, filesPort]) {
        if (port) {
          port.onmessage = null;
          port.close();
        }
      }
      linkPort = filesPort = null;
      files.close();
    };
    const reply = (message: Record<string, unknown>) => frame.current?.contentWindow?.postMessage({ steadBoard: 1, ...message }, "*");
    const onLinkMessage = (e: MessageEvent) => {
      if (!frame.current || e.data?.steadBoard !== 1 || e.data?.type !== "open-link") {
        return;
      }
      const url = parseExternalBoardURL(e.data.url);
      if (!url || linkGuard.allow(userActive() && document.activeElement === frame.current)) {
        return;
      }
      if (boardLinkHost.mode === "web") {
        setPendingLink(url);
        return;
      }
      void OpenBoardURL(url).catch((err: { message?: string }) => announce(err?.message ?? "The link could not be opened."));
    };
    const shownGrant = grant.current;
    const files = fileBridge((op, args, signal, piece) => {
      if (!shownGrant) return Promise.reject({ code: "no_access", message: "the owner has not given this board access to a folder" });
      if (mediaOps.has(op)) return callBoardMedia(profileId, scope, revision, shownGrant, op, args, signal, piece);
      return callBoardFiles(profileId, scope, revision, shownGrant, op, args);
    }, (message, transfer = []) => filesPort?.postMessage(message, transfer));
    const flush = () => {
      if (!timer) return;
      clearTimeout(timer);
      timer = undefined;
      saveBusy.current.timer = false;
      const toSave = pending;
      pending = undefined;
      saveBusy.current.inFlight += 1;
      // A conflict means the board was rewritten; its old state is obsolete, not lost work.
      saveBoardState(profileId, scope, revision, toSave)
        .then(
          () => {
            unsaved.current = false;
          },
          (err) => {
            if (err?.code !== "conflict") {
              unsaved.current = true;
              announce(`Board state not saved: ${err?.message ?? err}`);
            }
          },
        )
        .finally(() => {
          saveBusy.current.inFlight = Math.max(0, saveBusy.current.inFlight - 1);
          if (saveBusy.current.recheck && !saveBusy.current.timer && saveBusy.current.inFlight === 0 && !unsaved.current) {
            saveBusy.current.recheck = false;
            setStateRecheck((n) => n + 1);
          }
        });
    };
    const onMessage = (e: MessageEvent) => {
      if (!frame.current || e.source !== frame.current.contentWindow || e.data?.steadBoard !== 1) {
        return;
      }
      if (e.data.type === "ready") {
        if (!rendered.current && current.current) {
          rendered.current = true;
          docState.current = canonicalState(current.current.state);
          const fresh = latest.current.revision === revision && latest.current.version !== "";
          renderedVersion = fresh ? latest.current.version : "";
          const doc = boardDocument(fresh ? { ...current.current, data: latest.current.data } : current.current, scheme());
          const ch = new MessageChannel();
          linkPort = ch.port1;
          linkPort.onmessage = onLinkMessage;
          const fileChannel = new MessageChannel();
          filesPort = fileChannel.port1;
          filesPort.onmessage = (m) => files.receive(m.data ?? {});
          frame.current.contentWindow?.postMessage({ steadBoard: 1, type: "render", doc }, "*", [ch.port2, fileChannel.port2]);
        }
      } else if (e.data.type === "mounted") {
        if (rendered.current && latest.current.revision === revision && latest.current.version !== "" && latest.current.version !== renderedVersion) {
          renderedVersion = latest.current.version;
          reply({ type: "data", data: latest.current.data });
        }
      } else if (e.data.type === "left") {
        // The frame navigated away from the board document: replace it with a fresh board.
        closePorts();
        setPendingLink("");
        setMount((n) => n + 1);
      } else if (e.data.type === "state") {
        if (follower.current) {
          if (!editing()) return;
          follower.current = false;
        }
        pending = e.data.state;
        docState.current = canonicalState(e.data.state);
        saveBusy.current.timer = true;
        if (deferredState.current) {
          deferredState.current = null;
          saveBusy.current.recheck = true;
        }
        timer ??= setTimeout(flush, stateSaveMs);
      } else if (e.data.type === "drained" && drainWaiters.length) {
        flush();
        resolveDrain();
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
        follower.current = false; // a click in this copy; the focus is gone when the answer changes the state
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
    const onLoad = () => {
      if (++loads > 2) {
        closePorts();
        setPendingLink("");
        setMount((n) => n + 1);
      }
    };
    const el = frame.current;
    el?.addEventListener("load", onLoad);
    window.addEventListener("message", onMessage);
    const drainAndFlush = (): Promise<void> => {
      flush();
      if (!rendered.current || !frame.current?.contentWindow) return Promise.resolve();
      return new Promise<void>((resolve) => {
        drainWaiters.push(resolve);
        reply({ type: "drain" });
      });
    };
    const applyDeferred = () => {
      const b = deferredState.current;
      if (!b || editing() || unsaved.current) return;
      if (saveBusy.current.timer || saveBusy.current.inFlight > 0) {
        deferredState.current = null;
        saveBusy.current.recheck = true;
        return;
      }
      if (Date.now() - lastStateAt.current < stateCalmMs) return;
      deferredState.current = null;
      if (b.revision === current.current?.revision && canonicalState(b.state) !== docState.current) {
        follower.current = true;
        setLoaded({ id: boardIdentity, board: b });
        setMount((m) => m + 1);
      }
    };
    // Asked by time: no event reaches this page when the window loses the focus while the frame has it.
    const focusPoll = setInterval(applyDeferred, focusPollMs);
    window.addEventListener("pagehide", flush);
    stateFlushers.add(drainAndFlush);
    return () => {
      el?.removeEventListener("load", onLoad);
      clearInterval(focusPoll);
      window.removeEventListener("message", onMessage);
      window.removeEventListener("pagehide", flush);
      stateFlushers.delete(drainAndFlush);
      deferredState.current = null;
      resolveDrain();
      closePorts();
      setPendingLink("");
      flush();
    };
  }, [profileId, scope, revision, mount, frameMounted, grant.current]);

  useEffect(() => {
    if (!standalone || !shown || !board) return;
    const prev = document.title;
    document.title = board.title || board.name || "Board";
    return () => {
      document.title = prev;
    };
  }, [standalone, shown, board?.title, board?.name]);

  if (!board && error) {
    return (
      <div class="board-host">
        {leading && <div class="board-meta t3">{leading}</div>}
        <p class="board-note err">{error}</p>
      </div>
    );
  }
  if (!board) {
    return (
      <div class="board-host">
        {leading && <div class="board-meta t3">{leading}</div>}
        <p class="board-note">Loading board…</p>
      </div>
    );
  }
  if (!shown) {
    return (
      <div class="board-host">
        {leading && <div class="board-meta t3">{leading}</div>}
        <p class="board-note board-empty">{empty}</p>
        {board.files?.grant && <BoardAccessControl profileId={profileId} scope={scope} board={board} onChange={() => setReload((n) => n + 1)} />}
      </div>
    );
  }
  const canPopout = !standalone && canOpenBoardWindow() && (scope === "global" || scope.startsWith("global:"));
  return (
    <div class="board-host" ref={host} tabIndex={-1} data-revision={board.revision}>
      <div class="board-meta t3">
        {leading}
        <b class="board-title">{board.title || board.name || "Untitled board"}</b>
        <span>
          revision {board.revision}
          {board.updated_at ? ` · ${relative(board.updated_at)}` : ""}
        </span>
        <Sources sources={sources} />
        {error && (
          <span class="board-source-err" role="status">
            {error}
          </span>
        )}
        {dataError && (
          <span class="board-source-err" role="status">
            {dataError}
          </span>
        )}
        <BoardAccessControl profileId={profileId} scope={scope} board={board} onChange={() => setReload((n) => n + 1)} />
        <span class="board-meta-actions">
          {standalone && pinControl && (
            <IconButton
              icon="pin"
              label={pinControl.pinned ? "Stop keeping on top" : "Keep on top"}
              on={pinControl.pinned}
              dense
              class="board-window-pin"
              onClick={pinControl.toggle}
            />
          )}
          <IconButton icon="refresh" label="Refresh data" dense class="board-refresh" onClick={() => (error && setReload((n) => n + 1), feed.current?.request(true))} />
          {canPopout && <IconButton icon="external" label="Open in new window" dense class="board-popout" onClick={() => openBoardWindow(profileId, scope)} />}
        </span>
      </div>
      {pendingLink && <BoardLinkBar url={pendingLink} onDismiss={() => setPendingLink("")} />}
      <iframe key={`${profileId}\n${scope}\n${board.revision}\n${mount}\n${grant.current}`} ref={frame} class="board-frame" title={board.title || board.name || "Board"} sandbox={boardSandbox} src={boardPageURL} />
    </div>
  );
}
