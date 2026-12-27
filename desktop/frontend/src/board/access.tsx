// The owner's side of a board's file access: the request and the present grant
// beside the board's title, and the dialog that allows, refuses or revokes. It is
// outside the board frame, so board code can neither draw over it nor press it.
import { useState } from "preact/hooks";
import { LocalSheet } from "../shell/local-sheet";
import { announce } from "../shell/state";
import { Button } from "../ui";
import { Icon } from "../ui/icons";
import { answerBoardAccess, type AccessAnswer, type Board, type BoardFolder } from "./api";

const modeLabel = { read: "Read only", "read-write": "Read and write" };
const accessLabel = (f: BoardFolder) => `${modeLabel[f.mode]}: ${f.media ? "text, pictures, video and audio" : "text files only"}`;
const folderName = (folder: string) => folder.slice(folder.lastIndexOf("/") + 1) || folder;

/** The caveats are in docs/boards.md, "Files in a board"; the dialog says the one thing that decides. */
function Meaning({ shown, before }: { shown: BoardFolder; before?: BoardFolder }) {
  const write = shown.mode === "read-write";
  const same = before?.folder === shown.folder ? before : undefined;
  const can = shown.media
    ? write
      ? "read, change and delete text files, read pictures, video and audio, and add pictures"
      : "read text files, pictures, video and audio"
    : write
      ? "read, change and delete text files"
      : "read text files";
  return (
    <div class="board-access-meaning">
      {same && shown.media && !same.media && <p>New: pictures, video and audio. So far you allowed text files only.</p>}
      {same?.media && !shown.media && <p>No longer: pictures, video and audio.</p>}
      {same?.mode === "read-write" && !write && <p>No longer: changing and adding files.</p>}
      <p>Any code in this board can {can} in this folder, now and after the agent rewrites it.</p>
      <p>{write && "Stead keeps no backups. "}You can revoke access at any time.</p>
    </div>
  );
}

function AccessSheet({ board, shown, asked, answer, onClose }: { board: Board; shown: BoardFolder; asked: boolean; answer: (action: AccessAnswer) => Promise<string>; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const act = async (action: AccessAnswer) => {
    setBusy(true);
    const failed = await answer(action);
    setBusy(false);
    setError(failed);
    if (!failed) onClose();
  };
  const before = asked ? board.files?.grant : undefined;
  return (
    <LocalSheet title={asked ? "Give this board access to a folder?" : "This board can use a folder"} onClose={onClose} class="board-access">
      <dl class="board-access-facts">
        <dt>Board</dt>
        <dd>
          {board.title || board.name || "Untitled board"}
          {board.name && board.title && <span class="t3"> ({board.name})</span>}
        </dd>
        <dt>Folder</dt>
        <dd class="mono board-access-path">{shown.folder}</dd>
        <dt>Access</dt>
        <dd>{accessLabel(shown)}</dd>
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
              <span class="mono board-access-path">{before.folder}</span> ({accessLabel(before).toLowerCase()})
            </dd>
          </>
        )}
      </dl>
      {asked && <Meaning shown={shown} before={before} />}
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
            <Button variant="primary" disabled={busy} onClick={() => void act(shown.media ? "allow-media" : "allow")}>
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
    </LocalSheet>
  );
}

export function BoardAccessControl({ profileId, scope, board, onChange }: { profileId: string; scope: string; board: Board; onChange: () => void }) {
  // The dialog keeps what it opened with: the owner answers what they read, and the id makes Stead refuse a changed request.
  const [open, setOpen] = useState<{ shown: BoardFolder; asked: boolean } | null>(null);
  const { grant } = board.files ?? {};
  const request = board.files?.request?.refused ? undefined : board.files?.request;
  const answer = (shown: BoardFolder) => async (action: AccessAnswer) => {
    try {
      await answerBoardAccess(profileId, scope, shown.id, action);
      announce(action === "refuse" ? "Folder access refused" : action === "revoke" ? "Folder access revoked" : "Folder access allowed");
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
        <Button size="sm" class="board-access-grant" tip={`${grant.folder} · ${accessLabel(grant)}`} onClick={() => setOpen({ shown: grant, asked: false })}>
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
      {open && <AccessSheet board={board} shown={open.shown} asked={open.asked} answer={answer(open.shown)} onClose={() => setOpen((now) => (now === open ? null : now))} />}
    </>
  );
}
