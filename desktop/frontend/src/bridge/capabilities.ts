// Typed calls and DTOs for the capability routes of API-6 (runtime, context,
// skills, MCP, run events with usage, context.compact). Same Reply contract as
// wails.ts: a reply from another generation or profile is rejected as stale.

import { generation } from "./events";
import type { BoundedText, Receipt, Reply, RunTiming } from "./types";
import { staleGeneration, toError } from "./wails";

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

/** RuntimeReport is what a run started now would use ("would_load_now"). */
export interface RuntimeReport {
  conversation_id: string;
  applies: string;
  product: string;
  provider: string;
  model: string;
  thinking?: string;
  os: string;
  architecture: string;
  working_directory: string;
  python: string;
  execution: string;
  artifact_directory?: string;
  project_instructions: string[];
}

export interface SkillInfo {
  name: string;
  description: string;
  origin: "shared" | "configured" | "project" | string;
  type: string;
  path: string;
  disable_model_invocation?: boolean;
  python_import?: string;
}

export interface SkillWarning {
  path: string;
  code: string;
  message: string;
}

export interface SkillList {
  conversation_id?: string;
  skills: SkillInfo[];
  warnings: SkillWarning[];
}

export interface SkillFile {
  name: string;
  content: BoundedText;
}

export interface MCPConnection {
  id: string;
  name: string;
  status: "connected" | "pending" | "disabled" | "error" | string;
  verified_at?: string;
  /** Tools that are on, and all of them; 0 until the server has answered. */
  tool_count: number;
  tool_total: number;
  revision: string;
  error?: { kind: string; message: string };
}

export interface MCPConnectionList {
  connections: MCPConnection[];
}

export interface MCPTool {
  name: string;
  description?: string;
  input_schema: unknown;
  /** The part of the name before its first dot. */
  group?: string;
  /** What the server says the tool does; absent when it does not say. */
  effect?: "reads" | "changes";
  on: boolean;
  /** It appeared after the owner's last choice on this server. */
  new?: boolean;
}

export interface MCPToolList {
  connection_id: string;
  tools: MCPTool[];
  revision: string;
}

/** One tool, one group or, with neither, the connection. */
export interface MCPTarget {
  connection: string;
  tool?: string;
  group?: string;
}

export interface ContextBudget {
  context_tokens: number;
  reserved_output_tokens: number;
  safety_tokens: number;
  input_limit: number;
  estimated_input_tokens: number;
  estimate_basis: "reported" | "usage" | "calibrated" | "bytes";
  image_tokens_per_image: number;
  image_bytes: number;
  image_bytes_limit: number;
  /** The provider keeps and compacts the context itself: the input limit is not enforced and Stead does not compact it. Absent when false. */
  unbounded?: boolean;
}

export interface CompactionAttempt {
  status: string;
  kind?: string;
  attempts: number;
  through: number;
  completed_at?: string;
  /** When the attempt completed or failed; absent on attempts recorded before it existed. */
  finished_at?: string;
  error?: string;
}

export interface ContextState {
  conversation_id: string;
  budget: ContextBudget;
  /** fold_count is the Resident's selected folds; with folds, summary_through ends the newest one and does not bound what is folded. */
  current_manifest: { memory_sha: string; prompt_version: string; history_count: number; summary_through: number; fold_count: number };
  pending: boolean;
  status: string;
  /** When the last request was resolved, completed or failed. */
  finished_at?: string;
  last_attempt: CompactionAttempt | null;
}

/** Usage of one model call; an absent cache field was not reported, never zero. */
export interface Usage {
  input: number;
  output: number;
  cache_read?: number;
  cache_write?: number;
}

export interface RunUsage extends Usage {
  reported_calls: number;
  cache_reported_calls: number;
}

export type RunTimingWithUsage = RunTiming & { usage?: RunUsage };

export interface RunEvent {
  kind: "model" | "tool" | "host" | string;
  status: string;
  started_ns: number;
  finished_ns: number;
  detail: string;
  usage?: Usage;
}

export interface RunEvents {
  run_id: string;
  events: RunEvent[];
}

export const Runtime = (p: string, conversationID: string) => scoped<RuntimeReport>("Runtime", p, conversationID);
export const Context = (p: string, conversationID: string) => scoped<ContextState>("Context", p, conversationID);
/** Skills lists the profile skills; a conversation id adds its project skills. */
export const Skills = (p: string, conversationID: string) => scoped<SkillList>("Skills", p, conversationID);
export const Skill = (p: string, conversationID: string, name: string) => scoped<SkillFile>("Skill", p, conversationID, name);
export const MCPConnections = (p: string) => scoped<MCPConnectionList>("MCPConnections", p);
/** MCPTools contacts the server: call it only when the owner looks at the connections. */
export const MCPTools = (p: string, connectionID: string) => scoped<MCPToolList>("MCPTools", p, connectionID);
/** SwitchMCP changes nothing when the revision is no longer current, so repeating a request never applies it twice. */
export const SwitchMCP = (p: string, change: MCPTarget & { on: boolean; revision: string }) => scoped<unknown>("SwitchMCP", p, change);
export const RunEvents = (p: string, conversationID: string, runID: string) => scoped<RunEvents>("RunEvents", p, conversationID, runID);
/** RequestCompaction records intent; a settled receipt means requested, not compacted. */
export const RequestCompaction = (p: string, requestID: string, conversationID: string, focus: string) =>
  scoped<Receipt>("RequestCompaction", p, requestID, conversationID, focus);
