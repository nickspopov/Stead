// Typed calls for API-9c search (desktop/bindings.go Search, MemorySearch),
// with the same Reply contract as bridge/wails.ts.

import { generation } from "../bridge/events";
import type { BoundedText, Reply } from "../bridge/types";
import { staleGeneration, toError } from "../bridge/wails";

async function scoped<T>(method: string, profile: string, ...args: unknown[]): Promise<T> {
  let reply: Reply<T>;
  try {
    reply = (await window.go.main.App[method](profile, ...args)) as Reply<T>;
  } catch (err) {
    throw toError(err);
  }
  if (reply.generation !== generation.value || (reply.profile_id ?? "") !== profile) {
    throw { code: staleGeneration, message: "reply from another connection or profile", retryable: false };
  }
  return reply.data;
}

export interface SearchHit {
  conversation_id: string;
  message_id: number;
  role: string;
  snippet: BoundedText;
}

export interface SearchResults {
  query: string;
  hits: SearchHit[];
}

export interface MemoryMatch {
  path: string;
  snippet: BoundedText;
}

export interface MemorySearchResults {
  revision: string;
  query: string;
  matches: MemoryMatch[];
}

/** Search finds message text across the profile, newest first. */
export const Search = (p: string, query: string, limit: number) => scoped<SearchResults>("Search", p, query, limit);
/** MemorySearch searches committed memory at the current revision. */
export const MemorySearch = (p: string, query: string) => scoped<MemorySearchResults>("MemorySearch", p, query, "");
