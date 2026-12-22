// The parent half of SteadBoard.files: takes calls from the board's document,
// bounds how many run and wait, and answers each with a result or a stable error code.
// A media file goes to the document in pieces that are transferred, not copied, and
// the document makes the Blob: a Blob object here would hold the whole file until
// the browser collects garbage in this page, long after the board let go of it.

/** Board code gives op and args; which board, revision and grant they belong to is the parent's. signal ends a transfer whose document is gone. */
export type FileCall = (op: string, args: Record<string, unknown>, signal: AbortSignal, piece: (bytes: ArrayBuffer) => void) => Promise<unknown>;

export interface FileReply {
  id: unknown;
  result?: unknown;
  error?: { code: string; message: string };
  /** The next bytes of a media file, before the result. */
  piece?: ArrayBuffer;
}

/** internal/boardfiles codes, passed on as they are. */
const codes = new Set(["no_access", "read_only", "stale", "invalid", "not_found", "exists", "conflict", "too_large", "not_text", "not_media", "text_only", "rate_limited", "unavailable"]);
export const maxFileText = 1 << 20;
/** Two at a time: a slow disk must not take every connection of a web page. */
export const fileCallsRunning = 2;
/** Media has a lane of its own, so that text calls go on during a long transfer; each one can hold 500 MiB. */
export const transfersRunning = 2;
export const fileCallsWaiting = 60;

function fileError(err: unknown): { code: string; message: string } {
  const e = err as { code?: string; message?: string; retryable?: boolean };
  if (e?.code === "invalid_request") {
    return { code: "invalid", message: "the call is not valid" };
  }
  // Another failure is Stead's own; its text can name host paths.
  return e?.code && e.code !== "unavailable" && codes.has(e.code) ? { code: e.code, message: String(e.message ?? "") } : { code: "unavailable", message: "the file or folder cannot be used right now" };
}

const ops = new Set(["list", "read", "search", "write", "create", "rename", "remove"]);
export const mediaOps = new Set(["readMedia", "createPicture"]);
export const maxNewPicture = 20 << 20;
const maxFileArgument = 4096;

/** fileArguments copies the known arguments of a call, so nothing else a board sends is kept or passed on. */
function fileArguments(op: string, args: Record<string, unknown>): Record<string, unknown> | { code: string; message: string } {
  const out: Record<string, unknown> = {};
  for (const name of ["path", "to", "version", "query", "text", "recursive"]) {
    const value = args[name];
    if (value === undefined) continue;
    if (typeof value !== (name === "recursive" ? "boolean" : "string")) return { code: "invalid", message: `${name} has a wrong type` };
    if (typeof value === "string") {
      if (value.length > (name === "text" ? maxFileText : maxFileArgument)) return name === "text" ? { code: "too_large", message: "a file can have at most 1 MiB" } : { code: "invalid", message: `${name} is too long` };
      // Half of a surrogate pair has no UTF-8 form; sending it would change the text.
      if (/\p{Surrogate}/u.test(value)) return { code: "invalid", message: `${name} is not valid text` };
    }
    out[name] = value;
  }
  if (op === "createPicture") {
    if (!(args.blob instanceof Blob)) return { code: "invalid", message: "blob is not a Blob" };
    if (args.blob.size > maxNewPicture) return { code: "too_large", message: "a new picture can have at most 20 MiB" };
    out.blob = args.blob;
  }
  return out;
}

/** lane runs at most running calls at a time and keeps the others waiting. */
function lane(limit: number) {
  let running = 0;
  const waiting: (() => Promise<void>)[] = [];
  const next = () => {
    while (running < limit && waiting.length) {
      running++;
      void waiting.shift()!().finally(() => {
        running--;
        next();
      });
    }
  };
  return { waiting, add: (call: () => Promise<void>) => (waiting.push(call), next()) };
}

export function fileBridge(call: FileCall, reply: (message: FileReply, transfer?: Transferable[]) => void): { receive(message: { id?: unknown; op?: unknown; args?: unknown }): void; close(): void } {
  const text = lane(fileCallsRunning);
  const media = lane(transfersRunning);
  const gone = new AbortController();
  const receive = ({ id, op, args }: { id?: unknown; op?: unknown; args?: unknown }) => {
    if (!Number.isSafeInteger(id)) return;
    const refuse = (code: string, message: string) => reply({ id, error: { code, message } });
    if (typeof op !== "string" || !(ops.has(op) || mediaOps.has(op)) || !args || typeof args !== "object") {
      return refuse("invalid", "the call is not valid");
    }
    const checked = fileArguments(op, args as Record<string, unknown>) as Record<string, string>;
    if (checked.code) {
      return refuse(checked.code, checked.message);
    }
    const { waiting, add } = mediaOps.has(op) ? media : text;
    if (waiting.length >= fileCallsWaiting) {
      return refuse("rate_limited", "too many file calls; try again in a moment");
    }
    add(async () => {
      try {
        reply({ id, result: await call(op, checked, gone.signal, (piece) => reply({ id, piece }, [piece])) });
      } catch (err) {
        reply({ id, error: fileError(err) });
      }
    });
  };
  /** close forgets the calls that still wait and ends the transfers under way: their document is gone. */
  return { receive, close: () => ((text.waiting.length = media.waiting.length = 0), gone.abort()) };
}
