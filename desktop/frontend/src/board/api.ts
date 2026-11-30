// Typed calls for the board routes (GET /boards/{scope}, POST …/state, …/action).
// scope is "global" or a conversation id. Same Reply contract as bridge/wails.ts.
import { scoped } from "../bridge/wails";
import type { Receipt } from "../bridge/types";

export const globalScope = "global";

export interface Board {
  scope: "conversation" | "global";
  conversation_id?: string;
  title: string;
  html?: string;
  template?: string;
  data?: unknown;
  revision: number;
  updated_at?: string;
  state?: Record<string, unknown>;
}

export const readBoard = (profile: string, scope: string) => scoped<Board>("Board", profile, scope);
export const saveBoardState = (profile: string, scope: string, revision: number, state: unknown) => scoped<unknown>("SetBoardState", profile, scope, revision, state);
export const sendBoardAction = (profile: string, scope: string, requestID: string, revision: number, label: string, payload: unknown) =>
  scoped<Receipt>("BoardAction", profile, scope, requestID, revision, label, payload);
