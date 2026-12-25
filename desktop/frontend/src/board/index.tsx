// Wiring of the boards: the Board page (a searchable list on the left beside the
// shown board, with pinning, unseen dots and a collapsible list) and the
// conversation board in the side panel. The entry calls installBoard() once.
import "../ui/board.css";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import { isStale, Resident } from "../bridge/wails";
import { Frame } from "../panel/frame";
import { residentBoardScope } from "../resident/open";
import { info } from "../shell/data";
import { slots, type SectionProps } from "../shell/slots";
import { announce, mutationBlock, phone } from "../shell/state";
import { relative } from "../shell/time";
import { prefs, setPref } from "../state/prefs";
import { activeStore, targets } from "../state/profile";
import { Button, IconButton } from "../ui";
import { Icon } from "../ui/icons";
import { Menu, type MenuItem } from "../ui/Popover";
import { globalScope, listBoards, pinBoard, type BoardSummary } from "./api";
import { BoardFrame } from "./frame";
import { ResidentInspectionView } from "./resident";
import { boardEnvelope, boardUnseen, globalChanges, phoneBoardOpen, selectedBoard, widenForBoard } from "./state";

export interface BoardEntry {
  scope: string;
  name: string;
  label: string;
  updated_at?: string;
  pinned?: number;
  pinnable: boolean;
}

const boardEntry = (b: BoardSummary): BoardEntry => ({
  scope: b.scope,
  name: b.name,
  label: b.title || b.name || "Board",
  updated_at: b.updated_at,
  pinned: b.pinned,
  pinnable: true,
});

const timestampOf = (iso?: string): number => {
  if (!iso) return -Infinity;
  const t = Date.parse(iso);
  return Number.isNaN(t) ? -Infinity : t;
};

/** orderBoards groups pinned boards (in pin order) ahead of recently changed boards (newest first). */
export function orderBoards(entries: BoardEntry[]): { pinned: BoardEntry[]; recent: BoardEntry[]; all: BoardEntry[] } {
  const pinned: BoardEntry[] = [];
  const recent: BoardEntry[] = [];
  for (const e of entries) {
    if ((e.pinned ?? 0) > 0) {
      pinned.push(e);
    } else {
      recent.push(e);
    }
  }
  pinned.sort((a, b) => (a.pinned ?? 0) - (b.pinned ?? 0) || a.label.localeCompare(b.label) || a.scope.localeCompare(b.scope));
  recent.sort((a, b) => timestampOf(b.updated_at) - timestampOf(a.updated_at) || a.label.localeCompare(b.label) || a.scope.localeCompare(b.scope));
  return { pinned, recent, all: [...pinned, ...recent] };
}

function filterBoards(entries: BoardEntry[], query: string): BoardEntry[] {
  const q = query.trim().toLowerCase();
  if (!q) return entries;
  return entries.filter((e) => e.label.toLowerCase().includes(q) || e.name.toLowerCase().includes(q));
}

function BoardRow({
  profileId,
  entry,
  selected,
  unseen,
  canPin,
  onSelect,
  onTogglePin,
}: {
  profileId: string;
  entry: BoardEntry;
  selected: boolean;
  unseen: boolean;
  canPin: boolean;
  onSelect: (scope: string) => void;
  onTogglePin: (entry: BoardEntry) => void;
}) {
  const [menu, setMenu] = useState(false);
  const more = useRef<HTMLSpanElement>(null);
  const items: MenuItem[] =
    entry.pinnable && canPin
      ? [
          {
            id: "pin",
            icon: "pin",
            label: (entry.pinned ?? 0) > 0 ? "Unpin" : "Pin",
            disabled: !!mutationBlock.value,
            onSelect: () => onTogglePin(entry),
          },
        ]
      : [];
  const age = entry.updated_at ? relative(entry.updated_at) : "";
  return (
    <div role="listitem" class={`board-item${selected ? " sel" : ""}${unseen ? " unseen" : ""}`} data-scope={entry.scope} data-profile={profileId}>
      <button
        type="button"
        aria-current={selected ? "true" : undefined}
        aria-label={unseen ? `${entry.label}, changed` : undefined}
        data-board-row
        data-scope={entry.scope}
        class="board-row"
        onClick={() => onSelect(entry.scope)}
        onContextMenu={(e) => {
          if (!items.length) return;
          e.preventDefault();
          setMenu(true);
        }}
      >
        <span class="board-row-label t1">{entry.label}</span>
      </button>
      <span class="board-row-trail" ref={more}>
        <span class="board-row-meta">
          {unseen && <span class="board-row-dot" aria-hidden="true" />}
          {age && <span class="board-row-age num">{age}</span>}
        </span>
        {items.length > 0 && <IconButton icon="more" label="Board actions" dense class="board-row-more" onClick={() => setMenu(true)} />}
      </span>
      {menu && items.length > 0 && <Menu label="Board actions" items={items} anchor={more.current} onClose={() => setMenu(false)} />}
    </div>
  );
}

function BoardList({
  profileId,
  pinned,
  recent,
  scope,
  showingBoard,
  query,
  setQuery,
  canPin,
  onSelect,
  onTogglePin,
}: {
  profileId: string;
  pinned: BoardEntry[];
  recent: BoardEntry[];
  scope: string;
  showingBoard: boolean;
  query: string;
  setQuery: (next: string) => void;
  canPin: boolean;
  onSelect: (scope: string) => void;
  onTogglePin: (entry: BoardEntry) => void;
}) {
  const listRef = useRef<HTMLDivElement>(null);
  const rows = () => Array.from(listRef.current?.querySelectorAll<HTMLButtonElement>("button[data-board-row]") ?? []);
  const onListKeyDown = (e: KeyboardEvent) => {
    const buttons = rows();
    if (!buttons.length) return;
    const active = document.activeElement as HTMLElement | null;
    const activeItem = active?.closest<HTMLElement>(".board-item");
    const activeRow = activeItem?.querySelector<HTMLButtonElement>("button[data-board-row]") ?? null;
    const at = activeRow ? buttons.indexOf(activeRow) : -1;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      const next = at < 0 ? (step > 0 ? 0 : buttons.length - 1) : (at + step + buttons.length) % buttons.length;
      buttons[next]?.focus();
    } else if (e.key === "ArrowRight" && active === activeRow) {
      const moreBtn = activeItem?.querySelector<HTMLButtonElement>(".board-row-more");
      if (moreBtn) {
        e.preventDefault();
        moreBtn.focus();
      }
    } else if (e.key === "ArrowLeft" && activeRow && active !== activeRow) {
      e.preventDefault();
      activeRow.focus();
    } else if (e.key === "Home") {
      e.preventDefault();
      buttons[0]?.focus();
    } else if (e.key === "End") {
      e.preventDefault();
      buttons[buttons.length - 1]?.focus();
    }
  };
  const onSearchKeyDown = (e: KeyboardEvent) => {
    if (e.key === "ArrowDown") {
      const first = rows()[0];
      if (first) {
        e.preventDefault();
        first.focus();
      }
    }
  };
  const renderRow = (entry: BoardEntry) => {
    const selected = showingBoard && entry.scope === scope;
    const unseen = !selected && boardUnseen(profileId, entry.scope);
    return (
      <BoardRow
        key={entry.scope}
        profileId={profileId}
        entry={entry}
        selected={selected}
        unseen={unseen}
        canPin={canPin}
        onSelect={onSelect}
        onTogglePin={onTogglePin}
      />
    );
  };
  const empty = pinned.length === 0 && recent.length === 0;
  return (
    <>
      <div class="board-list-search">
        <label class="board-search">
          <Icon name="search" size={14} />
          <input
            type="search"
            class="board-filter"
            placeholder="Find a board"
            aria-label="Find a board"
            value={query}
            onInput={(e) => setQuery(e.currentTarget.value)}
            onKeyDown={onSearchKeyDown}
          />
        </label>
      </div>
      <div class="board-list" role="list" aria-label="Boards" ref={listRef} onKeyDown={onListKeyDown}>
        {pinned.length > 0 && <div class="board-list-head">Pinned</div>}
        {pinned.map(renderRow)}
        {pinned.length > 0 && recent.length > 0 && <div class="board-list-head">Recently changed</div>}
        {recent.map(renderRow)}
        {empty && <p class="board-list-empty">No matching boards.</p>}
      </div>
    </>
  );
}

/** useResident is the id of the profile's Resident while the daemon serves its inspection, "" without one, undefined until known. */
function useResident(store: SectionProps["store"]): [string | undefined, () => void, string] {
  const inspectable = info.value?.capabilities.includes("resident.inspection") ?? false;
  const [found, setFound] = useState<{ profileId: string; id?: string; error?: string }>({ profileId: "" });
  const [check, setCheck] = useState(0);
  useEffect(
    () =>
      onUpdate((envelope) => {
        const kind = envelope.event?.kind;
        if (targets(store, envelope) && (envelope.state === "connected" || kind === "resync" || kind === "resident.changed")) setCheck((n) => n + 1);
      }),
    [store],
  );
  useEffect(() => {
    if (!inspectable) return;
    let live = true;
    Resident(store.profileId).then(
      (r) => live && setFound({ profileId: store.profileId, id: r?.id ?? "" }),
      (e) => live && !isStale(e) && setFound({ profileId: store.profileId, error: e?.message || "Resident lookup failed" }),
    );
    return () => {
      live = false;
    };
  }, [store, inspectable, check]);
  const id = !inspectable ? "" : found.profileId === store.profileId ? found.id : undefined;
  return [id, () => setCheck((n) => n + 1), found.profileId === store.profileId ? found.error ?? "" : ""];
}

export function GlobalBoardPage({ store }: SectionProps) {
  const profileId = store.profileId;
  const changes = globalChanges.value[profileId] ?? 0;
  const [boards, setBoards] = useState<BoardSummary[]>([]);
  const [loadedProfile, setLoadedProfile] = useState("");
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [reloadList, setReloadList] = useState(0);
  const [resident, recheck, residentError] = useResident(store);
  const listColRef = useRef<HTMLDivElement>(null);
  const toggleWrapRef = useRef<HTMLSpanElement>(null);
  const prevProfileRef = useRef(profileId);
  const onPhone = phone.value;
  const listHidden = prefs.value.boardListHidden;
  const canPin = (info.value?.capabilities ?? []).includes("board.pin");
  const loaded = loadedProfile === profileId;

  useEffect(() => {
    let live = true;
    listBoards(profileId).then(
      (list) => live && (setBoards(list ?? []), setLoadedProfile(profileId), setError("")),
      (e) => live && !isStale(e) && (setLoadedProfile(profileId), setError(e?.message ?? String(e))),
    );
    return () => {
      live = false;
    };
  }, [profileId, changes, reloadList]);

  // Reset phoneBoardOpen when switching away from a profile or unmounting, never on initial mount
  // (so deep entries like openResidentBoard keep the target board open on a phone).
  useEffect(() => {
    if (prevProfileRef.current !== profileId) {
      prevProfileRef.current = profileId;
      phoneBoardOpen.value = false;
    }
  }, [profileId]);
  useEffect(
    () => () => {
      phoneBoardOpen.value = false;
    },
    [],
  );

  const entries = useMemo(() => {
    const list: BoardEntry[] = boards.length ? boards.map(boardEntry) : [{ scope: globalScope, name: "", label: "Board", pinnable: false }];
    if (resident) list.push({ scope: residentBoardScope, name: "resident", label: "Resident", pinnable: false });
    return list;
  }, [boards, resident]);

  const ordered = useMemo(() => orderBoards(entries), [entries]);
  const filtered = useMemo(() => orderBoards(filterBoards(ordered.all, query)), [ordered, query]);

  const hasList = entries.length > 1;
  useEffect(() => {
    if (loaded && !hasList && phoneBoardOpen.peek()) {
      phoneBoardOpen.value = false;
    }
  }, [loaded, hasList]);

  const chosen = selectedBoard.value[profileId];
  // A selected Resident view waits for the presence read instead of opening (and marking seen) another board.
  const pending = chosen === residentBoardScope && resident === undefined;
  const chosenExists = !!chosen && ordered.all.some((t) => t.scope === chosen);
  const scope = chosenExists ? chosen : ordered.all[0].scope;

  const showListCol = hasList && (onPhone ? !phoneBoardOpen.value : !listHidden);
  const showMain = !onPhone || !hasList || phoneBoardOpen.value;

  // Fix the initial board in selectedBoard once the list has loaded so later reorders or pins
  // never jump the owner away from the board they are reading.
  useEffect(() => {
    if (!loaded || pending || !showMain || chosenExists) return;
    if (ordered.all[0]) {
      selectedBoard.value = { ...selectedBoard.value, [profileId]: ordered.all[0].scope };
    }
  }, [loaded, pending, showMain, chosenExists, profileId, ordered.all[0]?.scope]);

  const select = (next: string) => {
    selectedBoard.value = { ...selectedBoard.value, [profileId]: next };
    if (phone.peek() && hasList) {
      phoneBoardOpen.value = true;
    }
  };

  const togglePin = async (entry: BoardEntry) => {
    const block = canPin ? mutationBlock.value : "Pins need a newer host.";
    if (block) {
      announce(block);
      return;
    }
    const next = !(entry.pinned && entry.pinned > 0);
    try {
      await pinBoard(profileId, entry.scope, next);
      announce(`${next ? "Pinned" : "Unpinned"} ${entry.label}`);
      setReloadList((n) => n + 1);
    } catch (err) {
      if (!isStale(err)) {
        announce((err as { message?: string })?.message || "Could not change the pin");
      }
    }
  };

  const toggleList = () => {
    const next = !prefs.value.boardListHidden;
    setPref("boardListHidden", next);
    if (next) {
      queueMicrotask(() => toggleWrapRef.current?.querySelector<HTMLButtonElement>("button")?.focus());
    }
  };

  // If the list hides while focus is inside it, keep focus on the list toggle button.
  useEffect(() => {
    if (!showListCol && listColRef.current && (listColRef.current.contains(document.activeElement) || document.activeElement === document.body)) {
      toggleWrapRef.current?.querySelector<HTMLButtonElement>("button")?.focus();
    }
  }, [showListCol]);

  const leading =
    hasList && !onPhone ? (
      <span ref={toggleWrapRef} class="board-list-toggle-wrap">
        <IconButton
          icon="panelLeft"
          label={listHidden ? "Show board list" : "Hide board list"}
          dense
          aria-expanded={!listHidden}
          class="board-list-toggle"
          onClick={toggleList}
        />
      </span>
    ) : null;

  return (
    <section
      class="board-page"
      aria-label="Board"
      data-has-list={hasList ? "" : undefined}
      data-list={showListCol ? "shown" : "hidden"}
      data-open={hasList ? (phoneBoardOpen.value ? "board" : "list") : "board"}
    >
      {hasList && showListCol && (
        <div class="board-list-col" ref={listColRef}>
          <BoardList
            profileId={profileId}
            pinned={filtered.pinned}
            recent={filtered.recent}
            scope={scope}
            showingBoard={showMain}
            query={query}
            setQuery={setQuery}
            canPin={canPin}
            onSelect={select}
            onTogglePin={(entry) => void togglePin(entry)}
          />
        </div>
      )}
      {showMain && (
        <div class="board-main">
          {error && <p class="board-note err">Boards not listed: {error}</p>}
          {pending ? (
            <div class="board-host">
              {leading && <div class="board-meta t3">{leading}</div>}
              <div class="board-note">{residentError ? <>{residentError} <Button onClick={recheck}>Retry</Button></> : "Loading…"}</div>
            </div>
          ) : scope === residentBoardScope ? (
            <ResidentInspectionView key={`${profileId}\n${resident}`} store={store} onGone={recheck} leading={leading} />
          ) : (
            <BoardFrame
              key={`${profileId}\n${scope}`}
              profileId={profileId}
              scope={scope}
              leading={leading}
              empty="No global board yet. Stead puts shared plans, open questions and tables here when that is easier than chat."
            />
          )}
        </div>
      )}
    </section>
  );
}

export function BoardPanelView({ conversationId }: { conversationId: string }) {
  useEffect(widenForBoard, []);
  const profileId = activeStore.value.profileId;
  return (
    <Frame heading="Board">
      <BoardFrame key={`${profileId}\n${conversationId}`} profileId={profileId} scope={conversationId} empty="No board in this conversation yet. Stead puts open questions, plans and tables here when that is easier than chat." />
    </Frame>
  );
}

/** installBoard fills the Board page slot and follows board.changed; returns the uninstall function. */
export function installBoard(): () => void {
  slots.sections.board = GlobalBoardPage;
  const unsubscribe = onUpdate(boardEnvelope);
  return () => {
    unsubscribe();
    delete slots.sections.board;
  };
}
