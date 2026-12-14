// Wiring of the boards: the Board page (a top section with a tab per global
// board) and the conversation board in the side panel. The entry calls installBoard() once.
import "../ui/board.css";
import { useEffect, useState } from "preact/hooks";
import { onUpdate } from "../bridge/events";
import { isStale } from "../bridge/wails";
import { Frame } from "../panel/frame";
import { slots, type SectionProps } from "../shell/slots";
import { activeStore } from "../state/profile";
import { globalScope, listBoards, type BoardSummary } from "./api";
import { BoardFrame } from "./frame";
import { boardEnvelope, boardUnseen, globalChanges, selectedBoard, widenForBoard } from "./state";

const boardLabel = (b: BoardSummary) => b.title || b.name || "Board";

function BoardTabs({ profileId, boards, scope }: { profileId: string; boards: BoardSummary[]; scope: string }) {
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
          <button key={b.scope} type="button" role="tab" class="board-tab" aria-selected={on} tabIndex={on ? 0 : -1} data-scope={b.scope} aria-label={unseen ? `${boardLabel(b)}, changed` : undefined} onClick={() => select(b.scope)}>
            <span class="t1">{boardLabel(b)}</span>
            {unseen && <i class="board-tab-dot" />}
          </button>
        );
      })}
    </div>
  );
}

export function GlobalBoardPage({ store }: SectionProps) {
  const profileId = store.profileId;
  const changes = globalChanges.value[profileId] ?? 0;
  const [boards, setBoards] = useState<BoardSummary[]>([]);
  const [error, setError] = useState("");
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
  const chosen = selectedBoard.value[profileId];
  const scope = boards.some((b) => b.scope === chosen) ? chosen : (boards[0]?.scope ?? globalScope);
  return (
    <section class="board-page" aria-label="Board">
      {boards.length > 1 && <BoardTabs profileId={profileId} boards={boards} scope={scope} />}
      {error && <p class="board-note err">Boards not listed: {error}</p>}
      <BoardFrame key={`${profileId}\n${scope}`} profileId={profileId} scope={scope} empty="No global board yet. Stead puts shared plans, open questions and tables here when that is easier than chat." />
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
