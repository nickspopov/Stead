// DTOs of the local API (internal/localapi/types.go) and the desktop
// envelopes (desktop/app.go). Field names are the JSON names.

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
  final_message_id?: number;
  id: string;
  status: RunStatus;
  started_at?: string;
  finished_at?: string;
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
}

/** GET …/conversations/{id}/chat (capability "resident.chat"); items oldest first. */
export interface ChatPage {
  conversation_id: string;
  items: ChatItem[];
  has_more: boolean;
  /** The before cursor of the next older page; present when has_more. */
  next_before?: string;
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

export interface ModelCatalog {
  models: CatalogModel[];
}

export type EventKind =
  | "run.started"
  | "run.finished"
  | "message.appended"
  | "tool.started"
  | "tool.finished"
  | "child.changed"
  | "board.changed"
  | "job.occurred"
  | "shell.changed"
  | "memory.committed"
  | "snapshot.invalidate"
  | "profile.changed"
  | "resident.reply"
  | "resync";

export interface ApiEvent {
  seq: number;
  cursor: string;
  profile_id?: string;
  conversation_id?: string;
  kind: EventKind;
  payload?: unknown;
}
