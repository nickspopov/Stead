// Typed calls for the board routes (GET /boards, /boards/{scope}, …/data, POST …/state, …/action).
// scope is "global", "global:<slug>" or a conversation id. Same Reply contract as bridge/wails.ts.
import { scoped } from "../bridge/wails";
import type { Receipt } from "../bridge/types";
import { mediaRoot } from "../media/url";
import { softKeys } from "../shell/state";

export const globalScope = "global";

export interface Board {
  scope: string;
  conversation_id?: string;
  title: string;
  html?: string;
  template?: string;
  data?: unknown;
  revision: number;
  updated_at?: string;
  state?: Record<string, unknown>;
  name?: string;
  /** live boards poll their data while shown. */
  live?: boolean;
  files?: BoardAccess;
}

/** BoardFolder is a folder the agent asked for (request) or the owner granted (grant). */
export interface BoardFolder {
  id: string;
  folder: string;
  mode: "read" | "read-write";
  /** media includes pictures, video and audio; without it the access is for text files only. */
  media?: boolean;
  reason?: string;
  at: string;
  refused?: boolean;
}

/** AccessAnswer: a request that includes media is allowed by its own name, so a page that would not say so cannot allow it. */
export type AccessAnswer = "allow" | "allow-media" | "refuse" | "revoke";

export interface BoardAccess {
  request?: BoardFolder;
  grant?: BoardFolder;
}

/** BoardSummary lists a global board; scope is its full wire key. */
export interface BoardSummary {
  scope: string;
  name: string;
  title: string;
  conversation_id: string;
  revision: number;
  updated_at?: string;
  pinned?: number;
}

export interface BoardSource {
  updated_at?: string;
  error?: string;
  running?: boolean;
}

/** BoardData is the board's current data; version changes whenever data does. */
export interface BoardData {
  data?: unknown;
  version: string;
  sources: Record<string, BoardSource>;
}

export const listBoards = (profile: string) => scoped<BoardSummary[]>("Boards", profile);
export const pinBoard = (profile: string, scope: string, pinned: boolean) => scoped<void>("PinBoard", profile, scope, pinned);
export const readBoard = (profile: string, scope: string) => scoped<Board>("Board", profile, scope);
export const readBoardData = (profile: string, scope: string, revision: number, force: boolean) => scoped<BoardData>("BoardData", profile, scope, revision, force);
export const saveBoardState = (profile: string, scope: string, revision: number, state: unknown) => scoped<unknown>("SetBoardState", profile, scope, revision, state);
export const answerBoardAccess = (profile: string, scope: string, id: string, action: AccessAnswer) => scoped<unknown>("AnswerBoardAccess", profile, scope, id, action);
/** A phone or tablet holds the whole file in the browser's memory and does not say how much there is. */
const maxTouchMedia = 100 << 20;

/** callBoardMedia runs readMedia, which hands the bytes to piece, or createPicture over the byte route of the desktop handler or the web gateway. */
export async function callBoardMedia(profile: string, scope: string, revision: number, grant: string, op: string, args: Record<string, unknown>, signal: AbortSignal, piece: (bytes: ArrayBuffer) => void): Promise<unknown> {
  const path = String(args.path ?? "");
  const call = async (query: Record<string, string | number>, init: RequestInit = {}) => {
    const all = new URLSearchParams({ revision: String(revision), grant, path });
    Object.entries(query).forEach(([k, v]) => all.set(k, String(v)));
    const response = await fetch(`${mediaRoot.of(profile)}/boards/${encodeURIComponent(scope)}/media?${all}`, { ...init, signal });
    if (!response.ok) throw await response.json();
    return response;
  };
  if (op === "createPicture") {
    // Not the Blob itself: WebKit hands an app's own URL scheme an empty body for one.
    const body = await (args.blob as Blob).arrayBuffer();
    return (await call({ size: body.byteLength }, { method: "POST", headers: { "Content-Type": "application/octet-stream" }, body })).json();
  }
  // Piece by piece: WebKit takes a response from the app's own URL scheme without
  // holding the sender back, so a whole file would wait in the memory of the app too.
  let file = { type: "", size: 0, version: "" };
  let have = 0;
  do {
    const response = await call({ offset: have, version: file.version });
    file = JSON.parse(response.headers.get("Stead-Media")!);
    if (softKeys.value && file.size > maxTouchMedia) throw { code: "too_large", message: "this device may not have the memory for a file over 100 MiB; open it on a computer" };
    const bytes = await response.arrayBuffer();
    if (!bytes.byteLength && file.size) throw { code: "unavailable", message: "a piece of the file is missing" };
    have += bytes.byteLength;
    piece(bytes);
  } while (have < file.size);
  return { path, type: file.type };
}
export const callBoardFiles = (profile: string, scope: string, revision: number, grant: string, op: string, args: unknown) => scoped<unknown>("BoardFiles", profile, scope, revision, grant, op, args);
export const sendBoardAction = (profile: string, scope: string, requestID: string, revision: number, label: string, payload: unknown) =>
  scoped<Receipt>("BoardAction", profile, scope, requestID, revision, label, payload);
