// The parent half of SteadBoard.files: takes calls from the board's document,
// bounds how many run and wait, and answers each with a result or a stable error code.

/** Board code gives op and args; which board, revision and grant they belong to is the parent's. */
export type FileCall = (op: string, args: Record<string, unknown>) => Promise<unknown>;

export interface FileReply {
  type: "files";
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

export function fileBridge(call: FileCall, reply: (message: FileReply) => void): (message: { id?: unknown; op?: unknown; args?: unknown }) => void {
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
  return ({ id, op, args }) => {
    const refuse = (code: string, message: string) => reply({ type: "files", id, error: { code, message } });
    if (typeof op !== "string" || !args || typeof args !== "object") {
      return refuse("invalid", "the call is not valid");
    }
    const text = (args as { text?: unknown }).text;
    if (typeof text === "string" && text.length > maxFileText) {
      return refuse("too_large", "a file can have at most 1 MiB");
    }
    if (waiting.length >= fileCallsWaiting) {
      return refuse("rate_limited", "too many file calls; try again in a moment");
    }
    waiting.push(async () => {
      try {
        reply({ type: "files", id, result: await call(op, args as Record<string, unknown>) });
      } catch (err) {
        reply({ type: "files", id, error: fileError(err) });
      }
    });
    next();
  };
}
