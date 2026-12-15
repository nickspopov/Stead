// Wiring of the boards: the Board page (a top section with a tab per global
// board) and the conversation board in the side panel. The entry calls installBoard() once.
import "../ui/board.css";
import { useEffect, useState } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import { isStale, Resident } from "../bridge/wails";
import { Button } from "../ui";
import { Frame } from "../panel/frame";
import { residentBoardScope } from "../resident/open";
import { slots, type SectionProps } from "../shell/slots";
import { info } from "../shell/data";
import { activeStore, targets } from "../state/profile";
import { globalScope, listBoards, type BoardSummary } from "./api";
import { BoardFrame } from "./frame";
import { ResidentInspectionView } from "./resident";
import { boardEnvelope, boardUnseen, globalChanges, selectedBoard, widenForBoard } from "./state";

interface Tab {
  scope: string;
  label: string;
}

const boardTab = (b: BoardSummary): Tab => ({ scope: b.scope, label: b.title || b.name || "Board" });

function BoardTabs({ profileId, boards, scope }: { profileId: string; boards: Tab[]; scope: string }) {
  const select = (next: string) => (selectedBoard.value = { ...selectedBoard.value, [profileId]: next });
  const onKeyDown = (e: KeyboardEvent) => {
    const step = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!step) {
      return;
    }
    e.preventDefault();
    const at = (boards.findIndex((b) => b.scope === scope) + step + boards.length) % boards.length;
    select(boards[at].scope);
    ((e.currentTarget as HTMLElement).children[at] as HTMLElement | undefined)?.focus();
  };
  return (
    <div class="board-tabs" role="tablist" aria-label="Boards" onKeyDown={onKeyDown}>
      {boards.map((b) => {
        const on = b.scope === scope;
        const unseen = !on && boardUnseen(profileId, b.scope);
        return (
          <button key={b.scope} type="button" role="tab" class="board-tab" aria-selected={on} tabIndex={on ? 0 : -1} data-scope={b.scope} aria-label={unseen ? `${b.label}, changed` : undefined} onClick={() => select(b.scope)}>
            <span class="t1">{b.label}</span>
            {unseen && <i class="board-tab-dot" />}
          </button>
        );
      })}
    </div>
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
  const [error, setError] = useState("");
  const [resident, recheck, residentError] = useResident(store);
  useEffect(() => {
    let live = true;
    listBoards(profileId).then(
      (list) => live && (setBoards(list ?? []), setError("")),
      (e) => live && !isStale(e) && setError(e?.message ?? String(e)),
    );
    return () => {
      live = false;
    };
  }, [profileId, changes]);
  const tabs = boards.length ? boards.map(boardTab) : [{ scope: globalScope, label: "Board" }];
  if (resident) tabs.push({ scope: residentBoardScope, label: "Resident" });
  const chosen = selectedBoard.value[profileId];
  // A selected Resident tab waits for the presence read instead of opening (and marking seen) another board.
  const pending = chosen === residentBoardScope && resident === undefined;
  const scope = tabs.some((t) => t.scope === chosen) ? chosen : tabs[0].scope;
  return (
    <section class="board-page" aria-label="Board">
      {tabs.length > 1 && <BoardTabs profileId={profileId} boards={tabs} scope={scope} />}
      {error && <p class="board-note err">Boards not listed: {error}</p>}
      {pending ? (
        <div class="board-note">{residentError ? <>{residentError} <Button onClick={recheck}>Retry</Button></> : "Loading…"}</div>
      ) : scope === residentBoardScope ? (
        <ResidentInspectionView key={`${profileId}\n${resident}`} store={store} onGone={recheck} />
      ) : (
        <BoardFrame key={`${profileId}\n${scope}`} profileId={profileId} scope={scope} empty="No global board yet. Stead puts shared plans, open questions and tables here when that is easier than chat." />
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
