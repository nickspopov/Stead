// The parent half of SteadBoard.files: takes calls from the board's document,
// bounds how many run and wait, and answers each with a result or a stable error code.

/** Board code gives op and args; which board, revision and grant they belong to is the parent's. */
export type FileCall = (op: string, args: Record<string, unknown>) => Promise<unknown>;

export interface FileReply {
  id: unknown;
  result?: unknown;
  error?: { code: string; message: string };
}

/** internal/boardfiles codes, passed on as they are. */
const codes = new Set(["no_access", "read_only", "stale", "invalid", "not_found", "exists", "conflict", "too_large", "not_text", "rate_limited", "unavailable"]);
export const maxFileText = 1 << 20;
/** Two at a time: a slow disk must not take every connection of a web page. */
export const fileCallsRunning = 2;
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
const maxFileArgument = 4096;

/** fileArguments copies the known arguments of a call, so nothing else a board sends is kept or passed on. */
function fileArguments(args: Record<string, unknown>): Record<string, unknown> | { code: string; message: string } {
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
  return out;
}

export function fileBridge(call: FileCall, reply: (message: FileReply) => void): { receive(message: { id?: unknown; op?: unknown; args?: unknown }): void; close(): void } {
  let running = 0;
  const waiting: (() => Promise<void>)[] = [];
  const next = () => {
    while (running < fileCallsRunning && waiting.length) {
      running++;
      void waiting.shift()!().finally(() => {
        running--;
        next();
      });
    }
  };
  const receive = ({ id, op, args }: { id?: unknown; op?: unknown; args?: unknown }) => {
    if (!Number.isSafeInteger(id)) return;
    const refuse = (code: string, message: string) => reply({ id, error: { code, message } });
    if (typeof op !== "string" || !ops.has(op) || !args || typeof args !== "object") {
      return refuse("invalid", "the call is not valid");
    }
    const checked = fileArguments(args as Record<string, unknown>) as Record<string, string>;
    if (checked.code) {
      return refuse(checked.code, checked.message);
    }
    if (waiting.length >= fileCallsWaiting) {
      return refuse("rate_limited", "too many file calls; try again in a moment");
    }
    waiting.push(async () => {
      try {
        reply({ id, result: await call(op, checked) });
      } catch (err) {
        reply({ id, error: fileError(err) });
      }
    });
    next();
  };
  /** close forgets the calls that still wait: their document is gone. */
  return { receive, close: () => void (waiting.length = 0) };
}
