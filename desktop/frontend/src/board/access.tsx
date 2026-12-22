// The owner's side of a board's file access: the request and the present grant
// beside the board's title, and the dialog that allows, refuses or revokes. It is
// outside the board frame, so board code can neither draw over it nor press it.
import { useState } from "preact/hooks";
import { announce } from "../shell/state";
import { Button } from "../ui";
import { Icon } from "../ui/icons";
import { Sheet } from "../ui/Sheet";
import { answerBoardAccess, type Board, type BoardFolder } from "./api";

const modeLabel = { read: "Read only", "read-write": "Read and write" };
const folderName = (folder: string) => folder.slice(folder.lastIndexOf("/") + 1) || folder;

function Meaning({ mode }: { mode: BoardFolder["mode"] }) {
  const write = mode === "read-write";
  return (
    <ul class="board-access-meaning">
      <li>
        Any code in this board can {write ? "read, change, rename and delete" : "read"} the text files in this folder and its subfolders without asking again. The access stays when the agent rewrites that code.
      </li>
      {write && <li>Stead keeps no backup or older version of these files.</li>}
      <li>What the board reads can reach the agent and its model provider, and can leave in a link you open from the board.</li>
      <li>Hidden files, such as .env and .git, and links to other places are left out. You can revoke the access here at any time.</li>
    </ul>
  );
}

function AccessSheet({ board, shown, asked, answer, onClose }: { board: Board; shown: BoardFolder; asked: boolean; answer: (action: "allow" | "refuse" | "revoke") => Promise<string>; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const act = async (action: "allow" | "refuse" | "revoke") => {
    setBusy(true);
    const failed = await answer(action);
    setBusy(false);
    setError(failed);
    if (!failed) onClose();
  };
  const before = asked ? board.files?.grant : undefined;
  return (
    <Sheet title={asked ? "Give this board access to a folder?" : "This board can use a folder"} onClose={onClose} class="board-access">
      <dl class="board-access-facts">
        <dt>Board</dt>
        <dd>{board.title || board.name || "Untitled board"}</dd>
        <dt>Folder</dt>
        <dd class="mono">{shown.folder}</dd>
        <dt>Access</dt>
        <dd>{modeLabel[shown.mode]}</dd>
        {shown.reason && (
          <>
            <dt>Agent's reason</dt>
            <dd>{shown.reason}</dd>
          </>
        )}
        {before && (
          <>
            <dt>Replaces</dt>
            <dd>
              <span class="mono">{before.folder}</span> ({modeLabel[before.mode].toLowerCase()})
            </dd>
          </>
        )}
      </dl>
      <Meaning mode={shown.mode} />
      {error && (
        <p class="board-note err" role="alert">
          {error}
        </p>
      )}
      <div class="sheet-actions">
        {asked ? (
          <>
            <Button disabled={busy} onClick={() => void act("refuse")}>
              Don't allow
            </Button>
            <Button variant="primary" disabled={busy} onClick={() => void act("allow")}>
              Allow {modeLabel[shown.mode].toLowerCase()}
            </Button>
          </>
        ) : (
          <>
            <Button onClick={onClose}>Keep</Button>
            <Button variant="danger" disabled={busy} onClick={() => void act("revoke")}>
              Revoke access
            </Button>
          </>
        )}
      </div>
    </Sheet>
  );
}

export function BoardAccessControl({ profileId, scope, board, onChange }: { profileId: string; scope: string; board: Board; onChange: () => void }) {
  // The dialog keeps what it opened with: the owner answers what they read, and the id makes Stead refuse a changed request.
  const [open, setOpen] = useState<{ shown: BoardFolder; asked: boolean } | null>(null);
  const { grant } = board.files ?? {};
  const request = board.files?.request?.refused ? undefined : board.files?.request;
  const answer = (shown: BoardFolder) => async (action: "allow" | "refuse" | "revoke") => {
    try {
      await answerBoardAccess(profileId, scope, shown.id, action);
      announce(action === "allow" ? "Folder access allowed" : action === "refuse" ? "Folder access refused" : "Folder access revoked");
      return "";
    } catch (err) {
      return (err as { message?: string })?.message ?? String(err);
    } finally {
      onChange();
    }
  };
  return (
    <>
      {grant && (
        <Button size="sm" variant="ghost" class="board-access-grant" tip={`${grant.folder} · ${modeLabel[grant.mode]}`} onClick={() => setOpen({ shown: grant, asked: false })}>
          <Icon name="folder" size={14} />
          <span class="t1">{folderName(grant.folder)}</span>
          <span class="t3">{grant.mode === "read" ? "read" : "read and write"}</span>
        </Button>
      )}
      {request && (
        <div class="board-access-ask" role="region" aria-label="Folder access request">
          <Icon name="folder" size={14} />
          <span>This board asks to use a folder.</span>
          <Button size="sm" onClick={() => setOpen({ shown: request, asked: true })}>
            Review…
          </Button>
        </div>
      )}
      {open && <AccessSheet board={board} shown={open.shown} asked={open.asked} answer={answer(open.shown)} onClose={() => setOpen(null)} />}
    </>
  );
}
