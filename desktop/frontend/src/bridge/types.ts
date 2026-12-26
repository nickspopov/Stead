// DTOs of the local API (internal/localapi/types.go) and the desktop
// envelopes (desktop/app.go). Field names are the JSON names.

import type { Attachment } from "../transcript/step";
import type { RunUsage } from "./capabilities";

export interface ApiError {
  code: string;
  message: string;
  retryable: boolean;
  accepted?: boolean;
  command_id?: string;
  details?: Record<string, string>;
}

/** Every bound data method answers with this envelope (desktop/app.go Reply). */
export interface Reply<T> {
  generation: number;
  profile_id?: string;
  data: T;
}

/** The single Wails event "stead:update" (desktop/app.go Update). */
export interface Envelope {
  generation: number;
  profile_id?: string;
  state?: "connected" | "reconnecting";
  event?: ApiEvent;
  error?: string;
}

export interface HomeState {
  home: string;
  /** home is a host root: one socket serves every profile under it. */
  root?: boolean;
  /** The profile directory the owner chose under a root; selected first. */
  profile?: string;
  generation: number;
  connection?: "connected" | "reconnecting";
  error?: string;
  /** Desktop host supports opening a board in a separate native window (macOS). */
  board_windows?: boolean;
}

export interface BoardWindowPrefs {
  appearance: "system" | "light" | "dark";
  textSize: number;
}

/** A root or home the launcher found on this machine (desktop/app.go KnownHomes). */
export interface KnownHome {
  path: string;
  root?: boolean;
  /** The owner's last choice, attached at launch. */
  remembered?: boolean;
}

export type ProfileState = "starting" | "running" | "stopped" | "failed";

/** ProfileSlack is a profile's Slack transport status; never carries tokens. */
export interface ProfileSlack {
  configured: boolean;
  connected: boolean;
  error?: string;
  bot_user_id?: string;
}

/** Profile is one agent; a single-home daemon may omit everything but id and name. */
export interface Profile {
  id: string;
  name: string;
  mode?: string;
  state?: ProfileState;
  error?: string;
  /** provider/model default */
  model?: string;
  slack?: ProfileSlack;
}

export interface ProfileList {
  profiles: Profile[];
}

export interface BoundedText {
  text: string;
  bytes: number;
  truncated?: boolean;
}

export interface ModelSelection {
  provider: string;
  model: string;
  thinking?: string;
}

export interface Limits {
  max_body_bytes: number;
  max_input_bytes: number;
  max_page_rows: number;
  max_text_bytes: number;
  max_code_bytes: number;
  max_timing_runs: number;
  max_shell_tail_lines: number;
  max_shell_tail_bytes: number;
  max_memory_bytes: number;
  max_work_agents: number;
  max_event_bytes: number;
  /** Per uploaded file (POST …/attachments). */
  max_attachment_bytes: number;
}

export interface Info {
  protocol_version: number;
  daemon_instance: string;
  pid: number;
  state: string;
  home: string;
  product: string;
  default_model: ModelSelection;
  slack_enabled: boolean;
  memory_revision?: string;
  capabilities: string[];
  limits: Limits;
}

export type HostRole = "daemon" | "kernel" | "provider" | "shell" | "mcp" | "other";

export interface HostProcess {
  pid: number;
  ppid: number;
  role: HostRole;
  name: string;
  profile_id?: string;
  conversation_id?: string;
  shell_id?: string;
  /** The conversation or subagent that owns a kernel or shell. */
  conversation_title?: string;
  /** A shell's program and first argument ("go test"). */
  command?: string;
  /** Percent of one core since the previous sample; null on a process's first sample. */
  cpu_percent: number | null;
  rss_bytes: number;
  started_at: string;
}

/** GET /v1/host/resources (capability "host.resources"), daemon-wide. */
export interface HostResources {
  sampled_at: string;
  status: "ok" | "partial" | "unavailable";
  reason?: string;
  cpu_percent: number | null;
  rss_bytes: number;
  processes: number;
  kernels: number;
  rows: HostProcess[];
  truncated?: boolean;
}

export type RunStatus = "running" | "completed" | "failed" | "cancelled" | "interrupted";

export interface RunState {
  model_delayed?: boolean;
  final_message_id?: number;
  id: string;
  status: RunStatus;
  started_at?: string;
  finished_at?: string;
  /** Why a failed run ended ("model/sign-in"), and provider/model of its last model call; only when recorded. */
  failure?: string;
  failed_model?: string;
}

export type Origin = "slack" | "local" | "child" | "archive";

export interface Conversation {
  id: string;
  name?: string;
  title: string;
  origin: Origin;
  writable: boolean;
  parent_id?: string;
  cwd?: string;
  model: ModelSelection;
  last_run?: RunState;
  active: boolean;
  last_activity_at?: string;
  /** Pending inputs (all modes) not yet started; absent when zero or from older daemons. */
  queued?: number;
  /** Present only on the profile's Resident. */
  resident?: ConversationResident;
  /** True when the conversation is opted into Background. */
  background?: boolean;
  /** ISO timestamp when the conversation entered Background; absent when not in Background. */
  background_since?: string;
  /** Place among the pinned conversations, lowest first; absent when not pinned. */
  pinned?: number;
  /** What the owner has not seen on any device; {} when nothing. Absent on subagents, archives and older hosts. */
  attention?: Attention;
  /** Due reminders waiting for the owner's answer, oldest showing first; opening the conversation does not clear them. */
  reminders?: Reminder[];
  /** The unfinished goal, or the reached one until it is closed (capability goal). */
  goal?: Goal;
  /** The goal could not be read: goal is the one last read here, or unknown when it is missing. */
  goal_unavailable?: boolean;
  /** The claude CLI's own tools the next run may use; only on claude-cli (capability native_tools.set). */
  native_tools?: string[];
}

/** NativeTool is a tool of the claude CLI or a connector of the owner's Claude account (localapi.NativeTool). */
export interface NativeTool {
  name: string;
  /** A connector waits for the owner to sign in on claude.ai. */
  sign_in?: boolean;
  /** A connector does not connect for another reason. */
  unavailable?: boolean;
}

/** The goal of a conversation (localapi.Goal). */
export interface Goal {
  id: string;
  text: string;
  /** Names the text; an edit says which one it was made from. */
  revision: string;
  /** idle: not paused, but nothing works on it. */
  state: "active" | "paused" | "idle" | "reached";
  reason?: "owner" | "stopped" | "step_limit" | "budget" | "waiting" | "scheduled" | "failed" | "interrupted";
  set_by?: "owner" | "agent";
  set_at: string;
  reached_at?: string;
  /** Without the pauses, as of as_of; it runs on while the goal is active or idle. Absent, like turns, for a goal of an earlier release. */
  elapsed_ms?: number;
  as_of: string;
  turns?: number;
  tokens: number;
  /** Some use was not reported. */
  tokens_partial?: boolean;
  /** Absent without a limit. */
  token_budget?: number;
}

/** What waits to be seen (localapi.Attention): each part names the newest unseen thing of its kind. */
export interface Attention {
  /** The newest unseen local reply; a part is 0 when nothing of that kind is unseen. */
  reply?: ReplyMark;
  failed_run?: string;
  failed_job?: number;
  /** Reading resumes after this message id. */
  read_from?: number;
}

/** What the page has shown the owner (localapi.SeenReport), in the positions Attention names. */
export interface SeenReport {
  message_id?: number;
  action_seq?: number;
  run_id?: string;
  failed_job?: number;
}

/** A due reminder the conversation's agent wrote for the owner. revision names the showing an answer is for. */
export interface Reminder {
  id: string;
  text: string;
  due_at: string;
  shown_at: string;
  revision: number;
}

/** Durable local-reply watermark: the Resident is unread when either part exceeds the seen one. */
export interface ReplyMark {
  message_id: number;
  action_seq: number;
}

export interface ConversationResident {
  mode: "on" | "stopping" | "off";
  epoch: number;
  local_reply: ReplyMark;
}

/** Row provenance (internal/localapi Source). */
export interface Source {
  kind: string;
  via?: string;
  id?: string;
  name?: string;
  relation?: string;
  event?: string;
  job_kind?: string;
  status?: string;
  update?: boolean;
  work_id?: string;
  request_id?: string;
  origin_request_id?: string;
  /** Owner inputs only: the key of the agent message the input replies to: a Chat key (f:… or a:…) in the Resident, m:<message id> in an ordinary conversation. */
  reply_to?: string;
  /** This owner input set the goal of the conversation. */
  goal?: boolean;
}

/** Artifact descriptor of API-7 (localapi.Artifact): playback only, on steps and on Resident Chat messages. */
export interface Artifact {
  id: number;
  name: string;
  mime: string;
  bytes: number;
  caption?: string;
  created_at: string;
  evicted?: boolean;
}

export type ChatKind = "input" | "final" | "message" | "reaction";
export type ChatAudience = "local" | "slack";

/** One communication item of the Resident chat; key is the stable merge key. */
export interface ChatItem {
  key: string;
  kind: ChatKind;
  audience: ChatAudience;
  run_id: string;
  message_id?: number;
  action_seq?: number;
  action_id?: string;
  target_message_id?: number;
  text?: BoundedText;
  /** Inputs only. */
  source?: Source;
  /** Inputs only: running | failed | cancelled | interrupted | replied | silent | unsent. */
  outcome?: string;
  /** Slack actions only; recorded is not delivered. */
  delivery?: string;
  created_at?: string;
  /** Inputs and finals only, numbered as on the message's transcript row. */
  attachments?: Attachment[];
  /** Reactions only: the Unicode glyph of text when known; absent for custom names. */
  emoji?: string;
  /** The Chat item this one answers: the owner input of a final or message, the agent message an owner input replies to. */
  quote?: ChatQuote;
  /** Messages only: the published artifacts the agent attached, in attach order. */
  artifacts?: Artifact[];
}

/** ChatQuote is a single-line excerpt (at most 200 runes) of a quoted Chat item; text is "" for an attachment-only input. */
export interface ChatQuote {
  key: string;
  /** peer: a Slack peer's input. */
  author: "owner" | "peer" | "agent";
  text: string;
  /** The quoted row no longer resolves. */
  missing?: boolean;
}

/** GET …/conversations/{id}/chat (capability "resident.chat"); items oldest first. */
export interface ChatPage {
  conversation_id: string;
  items: ChatItem[];
  has_more: boolean;
  /** The before cursor of the next older page; present when has_more. */
  next_before?: string;
  /** Around and after reads only: newer items exist, from the cursor next_after. */
  has_newer?: boolean;
  next_after?: string;
  local_reply: ReplyMark;
}

/** Payload of the "resident.reply" event. */
export interface ResidentReplyPayload {
  run_id: string;
  kind: Exclude<ChatKind, "input">;
  audience: ChatAudience;
  /** Finals only. */
  message_id?: number;
  /** Actions only. */
  action_seq?: number;
  action_id?: string;
  target_message_id?: number;
}

export type ResidentMode = "on" | "stopping" | "off";

/** GET …/resident; the bindings answer null for a profile without a Resident. */
export interface Resident {
  id: string;
  mode: ResidentMode;
  epoch: number;
  /** Stopping waits for the current run to end. */
  finishing?: boolean;
  error?: string;
}

/** Payload of the "resident.changed" event; its conversation_id is the Resident. */
export interface ResidentChangedPayload {
  mode: ResidentMode;
  epoch: number;
}

export interface ResidentInstructions {
  communication: boolean;
  folding: boolean;
  recall: boolean;
  memory: boolean;
  heartbeat: boolean;
  selfManagement: boolean;
}

/** Resident settings (internal/store ResidentSettings); writes send all of them. */
export interface ResidentSettings {
  slack: { dm: boolean; mentions: boolean };
  autoReply: boolean;
  prompt: string;
  agreement: boolean;
  budgetTokens: number;
  tailTokens: number;
  segmentTokens: number;
  /** UTF-8 bytes at most per fold; it applies only while foldTargetTokens is 0 and is kept unchanged otherwise. */
  foldTokens: number;
  /** Estimated tokens a fold aims for, below segmentTokens and at most 16,000; 0 = foldTokens caps folds instead. */
  foldTargetTokens: number;
  mergeFanIn: number;
  instructions: ResidentInstructions;
  /** Cache maintenance requests per UTC day, 0..36; the owner's grant, 0 = none. */
  prewarmDailyLimit: number;
  /** Idle minutes before a maintenance request, 0 or 40..50; 0 = paused or off. */
  prewarmMinutes: number;
  /** The owner's style for Resident voice calls, at most 8,192 UTF-8 bytes; "" for none. */
  voiceInstructions: string;
}

/** Cache maintenance on the Resident's current route; "unsupported" also without a selected model. */
export type ResidentPrewarmRoute = "unsupported" | "retention_required" | "available";

/** GET/POST …/instructions: per-agent owner instructions and revision. */
export interface OwnerInstructionsView {
  text: string;
  revision: number;
  max_chars: number;
}

/** POST …/instructions: text to save against the expected revision. */
export interface OwnerInstructionsRequest {
  text: string;
  revision: number;
  replace_damaged?: boolean;
}

/** GET/POST …/resident/settings; mode "absent" with defaults before creation. */
export interface ResidentSettingsView {
  mode: ResidentMode | "absent";
  epoch: number;
  /** Names mode, epoch and settings; a write sends the revision it read. */
  revision: string;
  settings: ResidentSettings;
  units: Record<string, string>;
  applies: string;
  /** The exact Instructions block the next run would show; "" for none. */
  instructions: string;
  /** The exact instructions a Resident voice call started now would send. */
  voiceCallInstructions: string;
  slackEnabled: boolean;
  prewarm: ResidentPrewarmRoute;
}

/** GET …/conversations/{id}/voice/preview: the starting transcript a Resident voice call started now would send. */
export interface ResidentVoicePreview {
  input: { role: "user" | "assistant"; text: string }[];
  messages: number;
  bytes: number;
}

/** POST …/resident/settings; preview renders without writing. */
export interface ResidentSettingsRequest {
  revision: string;
  settings: ResidentSettings;
  preview: boolean;
}

/** POST …/resident/mode; id and epoch are the ones the owner saw. */
export interface ResidentModeRequest {
  id: string;
  epoch: number;
  mode: "on" | "off";
  confirm: boolean;
}

/** Payload of the resident.create command; the Resident starts On. */
export interface ResidentCreatePayload {
  name: string;
  provider: string;
  model: string;
  thinking?: string;
  confirm_on: true;
  settings: ResidentSettings;
}

/** POST …/resident/heartbeat schedules a heartbeat job; request_id makes it idempotent. */
export interface ResidentHeartbeatRequest {
  id: string;
  epoch: number;
  request_id: string;
  name: string;
  prompt: string;
  interval_seconds: number;
  confirm: true;
}

export interface ResidentHeartbeatReply {
  job_id: string;
}

/** A message link with its time; open message_id in the Resident's conversation. */
export interface ResidentMessageMark {
  message_id: number;
  at: string | null;
}

export interface ResidentInspectionRun {
  run_id: string;
  status: RunStatus;
  reply: "auto" | "manual" | "";
  started_at: string | null;
  finished_at: string | null;
  /** Source class only: no IDs, names or text. audience and outcome on direct inputs only. */
  inputs: {
    message_id: number;
    at: string | null;
    kind?: string;
    via?: string;
    event?: string;
    job_kind?: string;
    audience?: ChatAudience;
    outcome?: string;
  }[];
  /** empty is a silent final; target_message_id is the input it was selected for. */
  final: { message_id: number; empty: boolean; target_message_id?: number; audience?: ChatAudience } | null;
  actions: { kind: string; audience: ChatAudience; target_message_id?: number; at: string | null }[];
  model_calls: number;
  tool_calls: number;
  failed_calls: number;
  model_ns: number;
  tool_ns: number;
  failure?: string;
  usage: RunUsage;
}

export interface ResidentInspectionFold {
  id: number;
  level: number;
  from: ResidentMessageMark;
  through: ResidentMessageMark;
  text_bytes: number;
  model: string;
  created_at: string | null;
  /** In the last accepted layout; false is prepared but not shown. */
  accepted: boolean;
}

/** One page, newest first; pass next_before back unchanged for older rows. */
export interface ResidentInspectionPage<T> {
  items: T[];
  has_more: boolean;
  next_before?: number;
}

export interface ResidentFoldUsage {
  phase: "inline" | "background";
  model: string;
  calls: number;
  errors: number;
  cancelled: number;
  unknown_usage: number;
  duration_ns: number;
  reported_calls: number;
  /** null when no call reported usage; sums cover reported_calls only. */
  tokens: { input: number; output: number; total: number; cache_read: number; cache_write: number } | null;
}

/** State of the Resident's cache maintenance in the inspection. */
export type ResidentPrewarmState = "unsupported" | "retention_required" | "disabled" | "waiting" | "scheduled" | "warming" | "paused" | "off";

/**
 * Today's (UTC day) cache maintenance requests. Token sums cover only requests
 * that reported usage; unknown_usage counts the rest. A reported cache read is
 * not a measured saving.
 */
export interface ResidentPrewarmUsage {
  day: string;
  attempts: number;
  hits: number;
  errors: number;
  cancelled: number;
  unknown_usage: number;
  input: number;
  cache_read: number;
  cache_write: number;
  output: number;
  last_at: string | null;
  last_outcome: "" | "hit" | "miss" | "error" | "cancelled" | "unknown";
}

/**
 * GET …/resident/inspection (capability "resident.inspection"). The overview
 * has every section; a runs_before or folds_before page has only resident_id
 * and that section. Times are RFC3339 or null when unknown.
 */
/** A stretch of an accepted Resident layout; message IDs need not be consecutive. */
export type ResidentSpan =
  | { kind: "messages"; from_id: number; through_id: number; messages: number }
  | { kind: "fold"; from_id: number; through_id: number; fold_id: number; level: number };

export interface ResidentInspection {
  resident_id: string;
  lifecycle?: { mode: ResidentMode; epoch: number; on_since: string | null; finishing: boolean; error?: string };
  activity?: {
    last_run: { run_id: string; status: RunStatus; started_at: string | null; finished_at: string | null } | null;
    last_input: { message_id: number; audience: ChatAudience; at: string | null } | null;
    last_action: { kind: "message" | "reaction"; audience: ChatAudience; target_message_id?: number; at: string | null } | null;
  };
  /** The last accepted layout; null before the first accepted request. */
  context?: {
    built_at: string | null;
    memory_sha: string;
    prompt_version: string;
    /** Verbatim messages between history_first_id and history_last_id; folds may sit between them. */
    history_count: number;
    history_first_id: number;
    history_last_id: number;
    /** The last message of the newest selected fold; verbatim messages may precede it. */
    folded_through: ResidentMessageMark | null;
    folds: { level: number; count: number }[];
    /** The layout oldest first: stretches of verbatim messages and selected folds. */
    spans: ResidentSpan[];
    owner_at: string | null;
    turn_at: string | null;
    /** Estimates unless estimate_basis is "reported". */
    budget: {
      context_tokens: number;
      reserved_output_tokens: number;
      safety_tokens: number;
      input_limit: number;
      estimated_input_tokens: number;
      estimate_basis: "reported" | "usage" | "calibrated" | "bytes";
      byte_input_tokens: number;
      media_tokens: number;
    };
  } | null;
  maintenance?: {
    prewarm: ResidentPrewarmState;
    prewarm_usage: ResidentPrewarmUsage;
    /** The next planned cache maintenance request; null when none is planned. */
    prewarm_next: string | null;
    /** The owner's daily limit of cache maintenance requests. */
    prewarm_limit: number;
    /** Empty or a fixed English text explaining the state. */
    prewarm_reason: string;
    fold_usage: ResidentFoldUsage[];
  };
  runs?: ResidentInspectionPage<ResidentInspectionRun>;
  folds?: ResidentInspectionPage<ResidentInspectionFold>;
}

export interface ConversationList {
  conversations: Conversation[];
  next_cursor?: string;
}

export type StepStatus = "running" | "ok" | "error" | "interrupted";

export interface Step {
  call_id: string;
  tool_name: string;
  code: BoundedText;
  status: StepStatus;
  result_message_id?: number;
  stdout?: BoundedText;
  stderr?: BoundedText;
  value?: BoundedText;
  error?: BoundedText;
  image_count?: number;
  duration_ms?: number;
}

export interface Row {
  id: number;
  kind: "user" | "assistant" | "step";
  text?: BoundedText;
  step?: Step;
}

export interface Queue {
  pending: number;
  steer_pending: number;
}

export interface Snapshot {
  version: string;
  conversation: Conversation;
  queue: Queue;
  rows: Row[];
  has_more: boolean;
}

export interface HistoryPage {
  conversation_id: string;
  rows: Row[];
  has_more: boolean;
}

export interface CreateConversationPayload {
  name: string;
  cwd?: string;
  provider?: string;
  model?: string;
  thinking?: string;
  background?: boolean;
  /** Only on claude-cli; the first run already has them. */
  native_tools?: string[];
}

export type InputMode = "follow_up" | "steer";

export interface Receipt {
  request_id: string;
  command_id: string;
  type: string;
  conversation_id: string;
  status: "accepted" | "settled" | "pending" | "rejected";
  duplicate?: boolean;
  work_id?: string;
  work_status?: string;
  mode?: string;
  run_id?: string;
  scope?: string[];
  detail?: string;
}

export interface WorkAgent {
  id: string;
  parent_id: string;
  depth: number;
  name: string;
  status: string;
  model: string;
  thinking?: string;
  progress?: string;
  activity?: string;
  tool_count: number;
  last_tool?: string;
  elapsed_seconds: number;
  result?: BoundedText;
  error?: BoundedText;
  /** RFC3339; only on a settled child, from the profile-wide /work. */
  finished_at?: string;
}

/** unsettled reports a child whose work is not over: pending, running, or waiting (its last turn ended while its commands or children run). */
export const unsettled = (a: WorkAgent) => a.status === "pending" || a.status === "running" || a.status === "waiting";

export interface WorkTree {
  root_id: string;
  agents: WorkAgent[];
  truncated?: boolean;
}

export interface Occurrence {
  id: string;
  status: string;
  scheduled_at: string;
  error?: BoundedText;
  delivery_status?: string;
}

export interface Job {
  id: string;
  name: string;
  kind: string;
  conversation_id: string;
  cron?: string;
  interval_seconds?: number;
  timezone?: string;
  next_at?: string;
  enabled: boolean;
  cancelled: boolean;
  delivery_mode: string;
  source: string;
  last_occurrence?: Occurrence;
}

export interface JobList {
  jobs: Job[];
}

export interface Shell {
  id: string;
  conversation_id: string;
  command: string;
  pid: number;
  status: string;
  running: boolean;
  exit_code: number | null;
  error?: string;
  persistent: boolean;
  cwd: string;
  generation: number;
  created_at: string;
  finished_at?: string;
}

export interface ShellList {
  shells: Shell[];
}

export interface ShellTail {
  shell: Shell;
  lines: number;
  output: BoundedText;
}

export interface KernelVariable {
  name: string;
  type: string;
  bytes: number;
}

export interface KernelSummary {
  conversation_id: string;
  has_checkpoint: boolean;
  checkpoint_version?: number;
  variables: KernelVariable[];
  omitted: string[];
  live: string;
  generation?: number;
}

export interface RunTiming {
  run_id: string;
  status: string;
  started_ns: number;
  finished_ns: number;
  model_calls: number;
  model_ns: number;
  tool_calls: number;
  tool_ns: number;
  failed_calls: number;
  wall_ns: number;
  idle_ns: number;
  queue_ns?: number;
}

export interface Timings {
  conversation_id: string;
  runs: RunTiming[];
}

export interface MemoryEntry {
  path: string;
  directory: boolean;
  description?: string;
  last_edited?: number;
}

export interface MemoryListing {
  revision: string;
  dir: string;
  index?: BoundedText;
  entries: MemoryEntry[];
  total: number;
}

export interface MemoryDay {
  date: string; // YYYY-MM-DD, UTC
  reads: number;
}

export interface MemoryStat {
  path: string;
  reads: number;
  reads_7d: number;
  reads_30d: number;
  last_read?: number;
  last_edited?: number;
  always_loaded: boolean;
}

export interface MemoryStats {
  revision: string;
  tracking_since: number;
  days: MemoryDay[];
  entries: MemoryStat[];
  total: number;
}

export interface MemoryFile {
  revision: string;
  path: string;
  content: BoundedText;
}

/** One commit that changed a memory file; author is a name only. */
export interface MemoryVersion {
  commit: string;
  parent?: string;
  time: number; // unix seconds
  author: string;
  message: string;
  change: "added" | "modified" | "deleted";
}

/** A page of a file's versions at a pinned revision, newest first. */
export interface MemoryHistory {
  revision: string;
  path: string;
  versions: MemoryVersion[];
  next_cursor?: string;
}

/** A file at one commit; content is absent where the file did not exist. */
export interface MemoryVersionSide {
  commit: string;
  content?: BoundedText;
}

/** A version beside its first parent's version; previous is absent for the root commit. */
export interface MemoryVersionPair {
  revision: string;
  path: string;
  current: MemoryVersionSide;
  previous?: MemoryVersionSide;
}

export interface ModelState {
  conversation_id: string;
  effective: ModelSelection;
  default: ModelSelection;
  applies: string;
}

export interface CatalogModel {
  provider: string;
  id: string;
  name: string;
  context_window: number;
  input: string[];
  reasoning: boolean;
  thinking_levels?: string[];
}

/** ContextSize is a model's context size for one agent, in tokens; CLI providers' models have none. */
export interface ContextSize {
  provider: string;
  model: string;
  /** The size from the next run; neither standard nor maximum when config.json sets it by hand. */
  current: number;
  standard: number;
  /** Absent when no larger size is known: no choice. */
  maximum?: number;
  /** Requests with more input tokens cost more at API prices; price_note says how much. */
  price_above?: number;
  price_note?: string;
}

export interface ContextSizes {
  models: ContextSize[];
}

export interface ModelCatalog {
  models: CatalogModel[];
}

export type EventKind =
  | "reminder.due"
  | "run.started"
  | "run.finished"
  | "message.appended"
  | "tool.started"
  | "tool.finished"
  | "child.changed"
  | "board.changed"
  | "board.state"
  | "job.occurred"
  | "shell.changed"
  | "memory.committed"
  | "snapshot.invalidate"
  | "profile.changed"
  | "resident.reply"
  | "resident.changed"
  | "resync";

export interface ApiEvent {
  seq: number;
  cursor: string;
  profile_id?: string;
  conversation_id?: string;
  kind: EventKind;
  at?: string;
  payload?: unknown;
}
