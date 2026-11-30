// Wiring of the boards: the global Board page (a top section) and the
// conversation board in the side panel. The entry calls installBoard() once.
import "../ui/board.css";
import { onUpdate } from "../bridge/events";
import { Frame } from "../panel/frame";
import { slots, type SectionProps } from "../shell/slots";
import { activeStore } from "../state/profile";
import { globalScope } from "./api";
import { BoardFrame } from "./frame";
import { boardEnvelope, widenForBoard } from "./state";
import { useEffect } from "preact/hooks";

export function GlobalBoardPage({ store }: SectionProps) {
  return (
    <section class="board-page" aria-label="Board">
      <BoardFrame profileId={store.profileId} scope={globalScope} empty="No global board yet. Stead puts shared plans, open questions and tables here when that is easier than chat." />
    </section>
  );
}

export function BoardPanelView({ conversationId }: { conversationId: string }) {
  useEffect(widenForBoard, []);
  return (
    <Frame heading="Board">
      <BoardFrame profileId={activeStore.value.profileId} scope={conversationId} empty="No board in this conversation yet. Stead puts open questions, plans and tables here when that is easier than chat." />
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
