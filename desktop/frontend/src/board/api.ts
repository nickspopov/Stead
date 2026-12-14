// Typed calls for the board routes (GET /boards, /boards/{scope}, …/data, POST …/state, …/action).
// scope is "global", "global:<slug>" or a conversation id. Same Reply contract as bridge/wails.ts.
import { scoped } from "../bridge/wails";
import type { Receipt } from "../bridge/types";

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
}

/** BoardSummary lists a global board; scope is its full wire key. */
export interface BoardSummary {
  scope: string;
  name: string;
  title: string;
  conversation_id: string;
  revision: number;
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
export const readBoard = (profile: string, scope: string) => scoped<Board>("Board", profile, scope);
export const readBoardData = (profile: string, scope: string, revision: number, force: boolean) => scoped<BoardData>("BoardData", profile, scope, revision, force);
export const saveBoardState = (profile: string, scope: string, revision: number, state: unknown) => scoped<unknown>("SetBoardState", profile, scope, revision, state);
export const sendBoardAction = (profile: string, scope: string, requestID: string, revision: number, label: string, payload: unknown) =>
  scoped<Receipt>("BoardAction", profile, scope, requestID, revision, label, payload);
