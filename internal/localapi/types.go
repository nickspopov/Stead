// Package localapi defines the V3 local client wire contract: JSON DTOs served
// by the daemon over its private Unix-socket HTTP endpoint and consumed by the
// Go client (TUI, desktop).
//
// This file holds types only. It deliberately imports no store, engine or task
// package, so a client binary never links SQLite or the runtime. Field origins
// are cited per type; "NEW" marks a field with no existing Go source.
package localapi

import (
	"encoding/json"
	"time"
)

// ProtocolVersion is the major wire version. Clients reject a different major.
const ProtocolVersion = 2

// Routes. Daemon-wide: /v1/info, /v1/models, /v1/profiles, /v1/events. Every
// other route is profile-scoped under /v1/profiles/{profile}; route paths in
// the comments below omit that prefix. The daemon serves only DefaultProfile;
// any other profile id answers CodeNotFound. A host (stead host) serves every
// profile under its root; DefaultProfile is the id of the root's "default" agent.
const DefaultProfile = "default"

// ModeHarness is the only profile execution mode implemented.
const ModeHarness = "harness"

// Profile is one agent served by the daemon. Name is config.json "name", else
// "Stead" for DefaultProfile and the capitalised id otherwise. State is a
// lifecycle state: starting, running, stopped or failed (Error says why).
type Profile struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Mode  string        `json:"mode,omitempty"`
	State string        `json:"state,omitempty"`
	Error string        `json:"error,omitempty"`
	Model string        `json:"model,omitempty"` // provider/model default
	Slack *ProfileSlack `json:"slack,omitempty"`
}

// ProfileSlack is a profile's Slack transport status; never carries tokens.
type ProfileSlack struct {
	Configured bool   `json:"configured"`
	Connected  bool   `json:"connected"`
	Error      string `json:"error,omitempty"`
}

// ProfileList is GET /v1/profiles.
type ProfileList struct {
	Profiles []Profile `json:"profiles"`
}

// Conversation origins. Origin decides writability in this slice.
const (
	OriginSlack = "slack" // has a route in slack.sqlite routes; writable, local answers stay local
	OriginLocal = "local" // root without a Slack route; writable
	OriginChild = "child" // task agent conversation (tasks agents row); read-only locally
	// OriginArchive is imported history (store.IsArchive); read-only and
	// listed only with origin=archive.
	OriginArchive = "archive"
)

// Command types accepted by POST /v1/profiles/{profile}/commands.
const (
	CommandConversationCreate = "conversation.create"
	CommandInputSubmit        = "input.submit"
	CommandConversationStop   = "conversation.stop"
	CommandModelSet           = "model.set"
	// CommandModelSetDefault changes the home default; it takes no conversation_id.
	CommandModelSetDefault = "model.set_default"
	// CommandNativeToolsSet turns a native tool of a claude-cli conversation on or off.
	CommandNativeToolsSet = "native_tools.set"
)

// Input delivery modes (tasks work.delivery_mode).
const (
	ModeFollowUp = "follow_up"
	ModeSteer    = "steer"
)

// Receipt statuses. A receipt never claims that a model run completed.
const (
	ReceiptAccepted = "accepted" // durably admitted; observe work_status/events for progress
	ReceiptSettled  = "settled"  // the native operation itself finished (create, model.set, stop request)
	ReceiptPending  = "pending"  // request bound, outcome unknown: retry the SAME request_id
	ReceiptRejected = "rejected" // nothing admitted; POST answers 400, GET returns this receipt
)

// Stop scopes. StopScopeConversation is the truthful label for Engine.Cancel:
// see StopPayload. StopScopeSubtree also stops the working subagents at any
// depth (engine.StopSubtree); on a settled subtree it changes nothing and its
// receipt has an empty Scope.
const (
	StopScopeConversation = "conversation"
	StopScopeSubtree      = "subtree"
)

// Effects reported in Receipt.Scope for conversation.stop, one per step of
// Engine.Cancel (internal/engine/engine.go).
const (
	StopActiveRun           = "active_run"            // run context cancelled, process generation advanced
	StopQueuedWork          = "queued_work"           // tasks.CancelConversation: pending/running work fenced
	StopGoal                = "goal"                  // engine.SuspendGoal "stopped by owner"
	StopNonPersistentShells = "non_persistent_shells" // processes.CancelOwner; persistent shells survive
	StopSubagents           = "subagents"             // subtree scope: working subagents were cancelled
)

// Event kinds on GET /v1/events.
const (
	EventRunStarted         = "run.started"
	EventRunFinished        = "run.finished"
	EventMessageAppended    = "message.appended"
	EventToolStarted        = "tool.started"
	EventToolFinished       = "tool.finished"
	EventChildChanged       = "child.changed"
	EventJobOccurred        = "job.occurred"
	EventShellChanged       = "shell.changed"
	EventMemoryCommitted    = "memory.committed"
	EventSnapshotInvalidate = "snapshot.invalidate"
	EventResync             = "resync"
)

// Error codes. HTTP status in parentheses.
const (
	CodeInvalidRequest = "invalid_request" // 400
	CodeForbidden      = "forbidden"       // 403: peer not verified as the owner UID
	CodeReadOnly       = "read_only"       // 403: conversation origin is child or archive
	CodeNotFound       = "not_found"       // 404
	CodeConflict       = "conflict"        // 409: request_id reused with a different command
	CodeStaleTarget    = "stale_target"    // 409: expected_run_id is not the running run
	CodeTooLarge       = "too_large"       // 413
	CodeUnsupported    = "unsupported"     // 422: capability not available in this daemon
	CodeOverloaded     = "overloaded"      // 429
	CodeUnavailable    = "unavailable"     // 503
	// CodeProfileUnavailable (409) names a stopped or failed profile; retrying does not help.
	CodeProfileUnavailable = "profile_unavailable"
)

// Error is the body of every non-2xx response.
type Error struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	// Accepted is true when the failure happened after durable admission;
	// the client must then inspect CommandID instead of assuming nothing ran.
	Accepted  bool              `json:"accepted,omitempty"`
	CommandID string            `json:"command_id,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
}

// BoundedText is untrusted text cut to a server limit. Bytes is the original
// size in bytes. When Truncated, Text holds the first part (head) of the
// original; shell tails hold the last part. NEW.
type BoundedText struct {
	Text      string `json:"text"`
	Bytes     int    `json:"bytes"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ModelSelection mirrors sessions.Selection (internal/sessions/sessions.go).
type ModelSelection struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking,omitempty"`
}

// Info is GET /v1/info. Never contains environment, tokens or config secrets.
type Info struct {
	ProtocolVersion int `json:"protocol_version"`
	// DaemonInstance changes on every daemon start. Diagnostic and cursor
	// prefix only; not authentication. NEW.
	DaemonInstance string `json:"daemon_instance"`
	PID            int    `json:"pid"`   // service.Status.PID
	State          string `json:"state"` // service.Status.State
	Home           string `json:"home"`  // canonical home path. NEW
	// Product, DefaultModel: engine.RuntimeInfo (internal/engine/runtime_info.go).
	Product      string         `json:"product"`
	DefaultModel ModelSelection `json:"default_model"`
	SlackEnabled bool           `json:"slack_enabled"` // NEW: Slack transport configured in this daemon
	// MemoryRevision is the committed agent memory HEAD (memory.Snapshot). NEW in API.
	MemoryRevision string `json:"memory_revision,omitempty"`
	// Capabilities lists supported command types, query routes and
	// "events.snapshot_resync". Clients gate controls on it.
	Capabilities []string `json:"capabilities"`
	Limits       Limits   `json:"limits"`
}

// Limits are the effective server bounds.
type Limits struct {
	MaxBodyBytes       int `json:"max_body_bytes"`
	MaxInputBytes      int `json:"max_input_bytes"`
	MaxPageRows        int `json:"max_page_rows"`   // store.RecentMessages allows 1..50
	MaxTextBytes       int `json:"max_text_bytes"`  // per BoundedText in transcript rows
	MaxCodeBytes       int `json:"max_code_bytes"`  // per step code
	MaxTimingRuns      int `json:"max_timing_runs"` // store.RecentRuns allows 1..100
	MaxShellTailLines  int `json:"max_shell_tail_lines"`
	MaxShellTailBytes  int `json:"max_shell_tail_bytes"`
	MaxMemoryBytes     int `json:"max_memory_bytes"` // per memory file / index
	MaxWorkAgents      int `json:"max_work_agents"`
	MaxEventBytes      int `json:"max_event_bytes"`      // per SSE frame
	MaxAttachmentBytes int `json:"max_attachment_bytes"` // per uploaded file (POST …/attachments)
}

// RunState is one run row, also the run summary of Snapshot.Runs and
// HistoryPage.Runs (internal/store/store.go runs: id, status,
// started_ns, finished_ns; store.LatestRun). Status is one of running,
// completed, failed, cancelled, interrupted. A running row after a crash is
// rewritten to interrupted by store.RecoverInterrupted.
type RunState struct {
	ModelDelayed   bool       `json:"model_delayed,omitempty"`
	FinalMessageID int64      `json:"final_message_id,omitempty"`
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	// Failure is a store Failure label ("model/sign-in") and FailedModel the
	// provider/model of the last model call; only in transcript run summaries of
	// failed runs, when recorded. run.finished carries them too.
	Failure     string `json:"failure,omitempty"`
	FailedModel string `json:"failed_model,omitempty"`
}

// Conversation is one row of GET /v1/conversations and the header of a snapshot.
type Conversation struct {
	ID string `json:"id"` // store conversations.id
	// Name: sessions.Session.Name for managed roots; tasks.Agent.Name for children.
	Name string `json:"name,omitempty"`
	// Title is Name (for an archive its source title), else a bounded
	// first-line preview of the first user message. Display only. NEW (derived).
	Title    string `json:"title"`
	Origin   string `json:"origin"`              // OriginSlack|OriginLocal|OriginChild|OriginArchive. NEW (derived)
	Writable bool   `json:"writable"`            // true for roots (OriginLocal, OriginSlack). NEW
	ParentID string `json:"parent_id,omitempty"` // tasks.Agent.ParentID for children
	CWD      string `json:"cwd,omitempty"`       // sessions.Session.CWD
	// Model is the selection the next run uses (engine.ConversationModel).
	Model ModelSelection `json:"model"`
	// NativeTools are the claude CLI's own tools the next run may use. Only a
	// conversation on claude-cli has them.
	NativeTools []string `json:"native_tools,omitempty"`
	// LastRun is the newest run (store.LatestRun), absent for a conversation
	// that never ran. Active == LastRun.Status == "running".
	LastRun *RunState `json:"last_run,omitempty"`
	Active  bool      `json:"active"`
	// LastActivityAt: newest of the last run start/finish; for an archive
	// the time of its last message. NEW (derived).
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`
	// Queued counts pending inputs of all modes (Host.QueueCounts); filled
	// by GET /v1/conversations only, absent when zero.
	Queued int `json:"queued,omitempty"`
	// Resident is set on the profile's Resident only.
	Resident *ConversationResident `json:"resident,omitempty"`
	// Background is true when the conversation is opted into Background
	// (derived from BackgroundSince != nil).
	Background bool `json:"background,omitempty"`
	// BackgroundSince is when the conversation entered Background; absent when not in Background.
	BackgroundSince *time.Time `json:"background_since,omitempty"`
	// BackgroundClearedAt is when the conversation last left Background; absent if never cleared.
	// Attention covers it; it stays for clients from before Attention.
	BackgroundClearedAt *time.Time `json:"background_cleared_at,omitempty"`
	// Pinned is the place among the owner's pinned conversations, lowest
	// first; absent when not pinned.
	Pinned int64 `json:"pinned,omitempty"`
	// Attention is what the owner has not seen. It is always set on the roots
	// of GET /v1/conversations and in their snapshots, and absent on others.
	Attention *Attention `json:"attention,omitempty"`
	// Reminders are the due reminders that wait for the owner, oldest
	// showing first. Reading the conversation does not clear them.
	Reminders []Reminder `json:"reminders,omitempty"`
	// Goal is the unfinished goal, or the reached one until it is closed.
	Goal *Goal `json:"goal,omitempty"`
	// GoalUnavailable is set only in lists when the goal could not be read.
	// Goal is then unknown, not absent. A snapshot returns the read error.
	GoalUnavailable bool `json:"goal_unavailable,omitempty"`
}

// ConversationList is GET /v1/conversations?origin=&limit=&cursor=.
// Default lists roots (slack and local); origin=child lists task agents,
// origin=archive imported history, newest last message first.
type ConversationList struct {
	Conversations []Conversation `json:"conversations"`
	NextCursor    string         `json:"next_cursor,omitempty"` // opaque
}

// Row kinds in a transcript.
const (
	RowUser      = "user"
	RowAssistant = "assistant"
	RowStep      = "step"
)

// Step statuses.
const (
	StepRunning     = "running"     // call committed, no result yet
	StepOK          = "ok"          // result without Python error
	StepError       = "error"       // Python error or skipped cell
	StepInterrupted = "interrupted" // host repair row: effects unknown
)

// Row is one safe transcript row mapped from store.Message
// (internal/store/store.go). ProviderData and image bytes are never sent.
// An assistant message carrying ToolCallID and its later role "tool" message
// with the same ToolCallID become one RowStep.
type Row struct {
	// ID is the store message id; for a step, the id of the call message.
	// It is the keyset for history paging.
	ID   int64  `json:"id"`
	Kind string `json:"kind"` // RowUser|RowAssistant|RowStep
	// Text is set for user and assistant rows. User rows include host-generated
	// inputs (for example subagent completion notices), as stored.
	Text *BoundedText `json:"text,omitempty"`
	Step *Step        `json:"step,omitempty"`
	// Source, CreatedAt and RunID describe the message whose id is ID (for a
	// step, the call; for a step without its call in the page, the result).
	// All three are absent on rows stored before provenance was recorded; a
	// client never infers them from text or neighbours.
	Source    *Source    `json:"source,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	// Attachments lists the images of a user row (bytes by Row.ID).
	Attachments []Attachment `json:"attachments,omitempty"`
	// Quote is the agent message an owner row of an ordinary conversation
	// replies to (Source.ReplyTo m:<id>), author agent; Missing when it no
	// longer resolves. Absent in the Resident, whose quotes are in its Chat.
	Quote *ChatQuote `json:"quote,omitempty"`
}

// Source mirrors store.Source (internal/store/store.go): who produced a row,
// recorded at admission. Kind is owner, assistant, tool, subagent, agent, host,
// job, channel or import (Via format, ID source conversation, Name title).
// Other fields depend on it: Via (owner: local|voice|slack; Relation owner on Slack rows whose sender
// the adapter checked), a Slack peer agent is channel slack with Relation peer, ID/Name/Relation (agent), ID/Name/
// Status/Update (subagent), Event (host, tool), ID/Name/JobKind (job), Via/ID/
// Name/Relation = channel/message id/sender/trust (channel). WorkID is
// the admitting work (QueueItem.WorkID) of a row that came from the work queue;
// RequestID the input.submit or channel.deliver request (Receipt.RequestID).
// OriginRequestID, on a host bash-done or subagent-done/update row, is the
// RequestID of the input that started the chain of runs this continuation
// belongs to; empty when unknown or when a run in that chain also absorbed
// input of another request.
type Source struct {
	Kind            string `json:"kind"`
	Via             string `json:"via,omitempty"`
	ID              string `json:"id,omitempty"`
	Name            string `json:"name,omitempty"`
	Relation        string `json:"relation,omitempty"`
	Event           string `json:"event,omitempty"`
	JobKind         string `json:"job_kind,omitempty"`
	Status          string `json:"status,omitempty"`
	Update          bool   `json:"update,omitempty"`
	WorkID          string `json:"work_id,omitempty"`
	RequestID       string `json:"request_id,omitempty"`
	OriginRequestID string `json:"origin_request_id,omitempty"`
	// ReplyTo is the key of the agent message an owner input replies to
	// (InputPayload.ReplyTo).
	ReplyTo string `json:"reply_to,omitempty"`
	// Goal: this owner input set the conversation's goal (InputPayload.Goal).
	Goal bool `json:"goal,omitempty"`
}

// Step is one python_repl cell. Code comes from the call Arguments {"code"};
// output fields come from the tool result text, which is a JSON
// kernel.Result {stdout, stderr, value, error} (internal/kernel/kernel.go)
// or a host error object {"error": ...}.
type Step struct {
	CallID          string      `json:"call_id"`   // store.Message.ToolCallID
	ToolName        string      `json:"tool_name"` // store.Message.ToolName, "python_repl"
	Code            BoundedText `json:"code"`
	Status          string      `json:"status"` // Step* constants
	ResultMessageID int64       `json:"result_message_id,omitempty"`
	// Output fields are omitted when empty.
	Stdout *BoundedText `json:"stdout,omitempty"`
	Stderr *BoundedText `json:"stderr,omitempty"`
	Value  *BoundedText `json:"value,omitempty"`
	Error  *BoundedText `json:"error,omitempty"`
	// ImageCount is the number of captured images; bytes are not sent. NEW.
	ImageCount int `json:"image_count,omitempty"`
	// Attachments lists the result images (bytes by ResultMessageID).
	Attachments []Attachment `json:"attachments,omitempty"`
	// Artifacts lists files the cell published (artifacts.publish), oldest first.
	Artifacts []Artifact `json:"artifacts,omitempty"`
	// DurationMS comes from the matching run_events tool row when the match
	// is unambiguous; omitted when unknown. See contract open questions.
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

// Queue counts admitted, not yet consumed local work for the conversation
// (tasks work rows in pending/receipt_unknown). NEW.
type Queue struct {
	Pending      int `json:"pending"`
	SteerPending int `json:"steer_pending"`
	// Items lists the pending inputs, oldest first (cancel with queue.cancel).
	Items []QueueItem `json:"items"`
}

// Snapshot is GET /v1/conversations/{id}/snapshot?limit=.
// Sections are read from separate stores and are observations, not one
// transaction across databases.
type Snapshot struct {
	// Version is the event cursor at the moment the snapshot was taken:
	// "<daemon_instance>:<seq>". Pass it as GET /v1/events?after=. NEW.
	Version string `json:"version"`
	// Conversation.LastRun is the current run; Active says it is running.
	Conversation Conversation `json:"conversation"`
	Queue        Queue        `json:"queue"`
	Rows         []Row        `json:"rows"` // chronological, newest last
	// HasMore is true when older rows exist; page with History before Rows[0].ID.
	HasMore bool `json:"has_more"`
	// Runs summarizes every run referenced by Rows[].RunID, oldest first.
	Runs []RunState `json:"runs"`
}

// HistoryPage is GET /v1/conversations/{id}/history?before=<message id>&limit=
// (older rows, HasMore: older rows remain) or ?after=<message id>&limit= (newer
// rows, HasMore: newer rows remain). before and after are exclusive. A page
// grows past limit rather than split a call from its result; a step whose call
// is not in the page (a call older than the bounded extension, or a result
// committed after the call was read) appears as its result alone with the same
// call_id, and clients coalesce by call_id.
type HistoryPage struct {
	ConversationID string `json:"conversation_id"`
	Rows           []Row  `json:"rows"` // chronological
	HasMore        bool   `json:"has_more"`
	// OldestID and NewestID are the lowest and highest message ids the page
	// read, including messages that map to no row (a page may have no rows
	// yet more to read). Pass OldestID as the next before= and NewestID as the
	// next after=. Both are absent when the page read nothing.
	OldestID int64 `json:"oldest_id,omitempty"`
	NewestID int64 `json:"newest_id,omitempty"`
	// Runs summarizes every run referenced by Rows[].RunID, oldest first.
	Runs []RunState `json:"runs"`
}

// Command is the POST /v1/commands body. RequestID is client-generated and
// stable across retries; the dedup key is owner + RequestID bound to Type,
// ConversationID and Payload.
type Command struct {
	RequestID      string          `json:"request_id"`
	Type           string          `json:"type"`
	ConversationID string          `json:"conversation_id,omitempty"`
	Payload        json.RawMessage `json:"payload"`
}

// CreateConversationPayload mirrors sessions.CreateOptions without CreatorID:
// an owner-created root has no creator.
type CreateConversationPayload struct {
	Name       string `json:"name"`
	CWD        string `json:"cwd,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Thinking   string `json:"thinking,omitempty"`
	Background bool   `json:"background,omitempty"`
	// NativeTools are the tools that are on (native_tools.set), for the first run on
	// (capability native_tools.set).
	NativeTools []string `json:"native_tools,omitempty"`
}

// InputPayload is input.submit. Mode follow_up queues a new turn (tasks
// Enqueue). Mode steer is consumed by the running run at its next tool-safe
// boundary (tasks.SteerExcept -> store.AppendRunInput); if intake already
// closed or no run is active, it runs as the next turn. Roots only; in an
// OriginSlack root steer is admitted as follow_up and the answer stays local.
type InputPayload struct {
	Text string `json:"text"`
	Mode string `json:"mode"` // ModeFollowUp|ModeSteer
	// AttachmentIDs are staged owner images (StagedAttachment.ID), at most
	// MaxInputAttachments, follow_up only. Consumed on admission.
	AttachmentIDs []string `json:"attachment_ids,omitempty"`
	// Voice marks Text as the owner's recognized speech: the row's
	// Source.Via is voice and the turn gets the host's voice instruction.
	// follow_up in a local root only.
	Voice *VoiceInput `json:"voice,omitempty"`
	// ResidentEpoch, when set, admits the input only while the conversation
	// is the Resident On at this epoch; otherwise 403 read_only and nothing
	// is admitted.
	ResidentEpoch int64 `json:"resident_epoch,omitempty"`
	// ReplyTo links an owner input to the agent message it replies to. In
	// the Resident: the Chat key f:<message id> of a final selected for an
	// input or a:<action seq> of a message action. In an ordinary conversation
	// (capability "input.reply_to"): m:<message id> of an assistant prose
	// row of that conversation (Row kind assistant). The model sees the link
	// as a host note quoting that message, never as the owner's words.
	// Not with Voice; refused with details.reason invalid_reply_to when the
	// key names no such message of this conversation.
	ReplyTo string `json:"reply_to,omitempty"`
	// Goal, when set, makes Text the goal of the conversation (capability
	// "goal"): text required, at most MaxGoalChars characters, not with Voice.
	Goal *InputGoal `json:"goal,omitempty"`
}

// VoiceInput is InputPayload.Voice. Context is the earlier voice dialogue, at
// most 1000 Unicode code points; the model sees it as context only, and
// it is never shown in history.
type VoiceInput struct {
	Context string `json:"context"`
}

// StopPayload is conversation.stop. It runs Engine.Cancel
// (internal/engine/engine.go), which is broad: it cancels the active run,
// fences all queued work of the conversation, suspends the goal, and stops non-persistent shells. Persistent shells,
// schedules and other conversations (including children) are not touched.
// Scope must equal StopScopeConversation so the client proves it showed this
// label (or StopScopeSubtree, which takes no ExpectedRunID). For a local
// conversation a non-empty ExpectedRunID must be the running
// run, else CodeStaleTarget; an empty one stops whatever runs, and with no run
// still fences the queue and stops non-persistent shells. For a Slack
// conversation it must be empty (Slack stop cannot be run-fenced); a non-empty
// value there is CodeUnsupported.
type StopPayload struct {
	ExpectedRunID string `json:"expected_run_id"`
	Scope         string `json:"scope"`
}

// ModelSetPayload is model.set: engine.SetConversationModel; applies from the
// conversation's next run. Also the payload of model.set_default: the home
// default (engine.SetDefaultModel, saved to config.json) from the next run of
// every conversation without its own selection. Empty Thinking keeps the
// current level.
type ModelSetPayload = ModelSelection

// NativeToolPayload is native_tools.set: one tool on or off from the
// conversation's next run, for roots and subagents on claude-cli. Naming one
// tool, not the list, keeps what another client has changed meanwhile.
type NativeToolPayload struct {
	Tool string `json:"tool"`
	On   *bool  `json:"on"`
}

// NativeToolList is GET /native-tools, the claude CLI's built-in tools (about
// a second), and GET /native-tools/connectors, the connectors of the owner's
// claude.ai account (several seconds). Neither makes a model request.
type NativeToolList struct {
	Tools []NativeTool `json:"tools"`
}

// NativeTool is one name native_tools.set takes.
type NativeTool struct {
	Name string `json:"name"`
	// SignIn: the owner has to sign in to the connector before it works.
	SignIn bool `json:"sign_in,omitempty"`
	// Unavailable: the connector does not connect for another reason.
	Unavailable bool `json:"unavailable,omitempty"`
}

// Receipt is the reply to POST /v1/commands (202 accepted or 200 settled) and
// to GET /v1/commands/{request_id}. Retrying the same RequestID with the same
// command returns the original receipt with Duplicate set.
type Receipt struct {
	RequestID      string `json:"request_id"`
	CommandID      string `json:"command_id"`
	Type           string `json:"type"`
	ConversationID string `json:"conversation_id"` // for create: the new conversation
	Status         string `json:"status"`          // Receipt* constants
	Duplicate      bool   `json:"duplicate,omitempty"`
	// WorkID/WorkStatus: tasks.Admission ID/Status for input.submit. Status
	// values are the tasks work statuses, read at receipt time.
	WorkID     string `json:"work_id,omitempty"`
	WorkStatus string `json:"work_status,omitempty"`
	Mode       string `json:"mode,omitempty"`
	// RunID is the stopped run for conversation.stop.
	RunID string `json:"run_id,omitempty"`
	// Scope lists what conversation.stop affected, from Engine.Cancel. NEW.
	Scope []string `json:"scope,omitempty"`
	// Detail is a short human note, for example a partial stop error.
	Detail string `json:"detail,omitempty"`
}

// WorkAgent is one node of the subagent tree: tasks.Agent
// (internal/tasks/tasks.go). The agent ID is also its conversation ID.
type WorkAgent struct {
	ID             string       `json:"id"`
	ParentID       string       `json:"parent_id"`
	Depth          int          `json:"depth"` // 1 = direct child of the root. NEW
	Name           string       `json:"name"`
	Status         string       `json:"status"`
	Model          string       `json:"model"`
	Thinking       string       `json:"thinking,omitempty"`
	Progress       string       `json:"progress,omitempty"`
	Activity       string       `json:"activity,omitempty"`
	ToolCount      int          `json:"tool_count"`
	LastTool       string       `json:"last_tool,omitempty"`
	ElapsedSeconds float64      `json:"elapsed_seconds"`
	Result         *BoundedText `json:"result,omitempty"`
	Error          *BoundedText `json:"error,omitempty"`
	// FinishedAt is set by GET /v1/work only, on a settled agent whose work
	// finished: the newest completion of its own work. A cancelled agent has
	// none until its run has stopped; snapshot.invalidate of work follows then.
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// WorkTree is GET /v1/conversations/{id}/work: every descendant of the root
// (tasks.Collect per parent), parents before children.
type WorkTree struct {
	RootID    string      `json:"root_id"`
	Agents    []WorkAgent `json:"agents"`
	Truncated bool        `json:"truncated,omitempty"` // MaxWorkAgents reached
}

// Settlement is GET /v1/conversations/{id}/settled: whether the work of a root
// and its whole subtree is finished, one coherent observation by the daemon
// (host.Settlement, engine.Settlement). Reasons lists what is still going on:
// run (an active run in the subtree), work (admitted input, task work or a
// pending subagent notice), shells (a running ordinary process or a pending
// completion notice), stopping (a stop in progress) or changing (stores kept
// changing during the observation); it is empty when Settled. HighWater is the
// conversation's newest message id and LastRun its newest run, from the same
// observation. LastWorkStatus and LastWorkError describe its most recently
// finished input (tasks work). Stopped is true when a stop of unfinished work
// was applied at or after the start of the newest run.
type Settlement struct {
	ConversationID string    `json:"conversation_id"`
	Settled        bool      `json:"settled"`
	Reasons        []string  `json:"reasons"`
	HighWater      int64     `json:"high_water"`
	LastRun        *RunState `json:"last_run,omitempty"`
	LastWorkStatus string    `json:"last_work_status,omitempty"`
	LastWorkError  string    `json:"last_work_error,omitempty"`
	Stopped        bool      `json:"stopped"`
}

// Job mirrors tasks.Job without Destination (a transport route). NEW: LastOccurrence.
type Job struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Kind            string      `json:"kind"`
	ConversationID  string      `json:"conversation_id"`
	Cron            string      `json:"cron,omitempty"`
	IntervalSeconds float64     `json:"interval_seconds,omitempty"`
	Timezone        string      `json:"timezone,omitempty"`
	NextAt          *time.Time  `json:"next_at,omitempty"`
	Enabled         bool        `json:"enabled"`
	Cancelled       bool        `json:"cancelled"`
	DeliveryMode    string      `json:"delivery_mode"`
	Source          string      `json:"source"`
	LastOccurrence  *Occurrence `json:"last_occurrence,omitempty"`
}

// Occurrence mirrors tasks.Occurrence.
type Occurrence struct {
	ID             string       `json:"id"`
	Status         string       `json:"status"`
	ScheduledAt    time.Time    `json:"scheduled_at"`
	Error          *BoundedText `json:"error,omitempty"`
	DeliveryStatus string       `json:"delivery_status,omitempty"`
}

// JobList is GET /v1/jobs?conversation_id= (optional filter).
type JobList struct {
	Jobs []Job `json:"jobs"`
}

// Shell mirrors processes.Handle (internal/processes/processes.go) without
// OwnerID, which is the ConversationID.
type Shell struct {
	ID             string     `json:"id"`
	ConversationID string     `json:"conversation_id"`
	Command        string     `json:"command"`
	PID            int        `json:"pid"`
	Status         string     `json:"status"`
	Running        bool       `json:"running"`
	ExitCode       *int       `json:"exit_code"`
	Error          string     `json:"error,omitempty"`
	Persistent     bool       `json:"persistent"`
	Cwd            string     `json:"cwd"`
	Generation     int64      `json:"generation"`
	CreatedAt      time.Time  `json:"created_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// ShellList is GET /v1/conversations/{id}/shells (processes.List).
type ShellList struct {
	Shells []Shell `json:"shells"`
}

// ShellTail is GET /v1/conversations/{id}/shells/{shell_id}/tail?lines=
// (processes.Poll + Tail). A live preview, not a replayable event.
type ShellTail struct {
	Shell  Shell       `json:"shell"`
	Lines  int         `json:"lines"`
	Output BoundedText `json:"output"` // combined output, last part kept
}

// KernelVariable is one saved name from kernel.Checkpoint.Variables
// (internal/kernel/kernel.go). Values are never sent.
type KernelVariable struct {
	Name  string `json:"name"`
	Type  string `json:"type"`  // JSON type: object, array, string, number, boolean, null
	Bytes int    `json:"bytes"` // size of the saved JSON value
}

// KernelSummary is GET /v1/conversations/{id}/kernel: the last durable
// checkpoint (state key "kernel/<id>"), not the live namespace.
type KernelSummary struct {
	ConversationID    string           `json:"conversation_id"`
	HasCheckpoint     bool             `json:"has_checkpoint"`
	CheckpointVersion int              `json:"checkpoint_version,omitempty"`
	Variables         []KernelVariable `json:"variables"`
	Omitted           []string         `json:"omitted"`
	// Live is "unknown" until a lock-safe engine kernel snapshot exists;
	// later absent|idle|busy. NEW.
	Live string `json:"live"`
	// Generation is engine.ProcessGeneration when known. NEW in API.
	Generation int64 `json:"generation,omitempty"`
}

// RunTiming mirrors store.RunTiming (internal/store/timing.go) plus the
// derived WallNS/IdleNS/QueueNS of cmd/stead/timing.go runTimingView.
// Zero times mean unknown. IdleNS is unexplained time, not "model idle".
type RunTiming struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status"`
	StartedNS  int64  `json:"started_ns"`
	FinishedNS int64  `json:"finished_ns"`
	ModelCalls int    `json:"model_calls"`
	ModelNS    int64  `json:"model_ns"`
	ToolCalls  int    `json:"tool_calls"`
	ToolNS     int64  `json:"tool_ns"`
	Failed     int    `json:"failed_calls"`
	WallNS     int64  `json:"wall_ns"`
	IdleNS     int64  `json:"idle_ns"`
	QueueNS    *int64 `json:"queue_ns,omitempty"`
	// Usage sums the run's model calls parsed from RunEvent details.
	Usage RunUsage `json:"usage"`
}

// Timings is GET /v1/conversations/{id}/timings?last= (store.RecentRuns),
// newest run first.
type Timings struct {
	ConversationID string      `json:"conversation_id"`
	Runs           []RunTiming `json:"runs"`
}

// RunEvent mirrors store.RunEvent. Detail is metadata only (for example
// "python_repl kernel-start"), never prompt, model or tool text.
type RunEvent struct {
	Kind       string `json:"kind"`   // model|tool|host
	Status     string `json:"status"` // ok|error|cancelled
	StartedNS  int64  `json:"started_ns"`
	FinishedNS int64  `json:"finished_ns"`
	Detail     string `json:"detail"`
	// Usage is parsed from a model event's Detail; nil when not reported.
	Usage *Usage `json:"usage,omitempty"`
}

// RunEvents is GET /v1/conversations/{id}/timings/{run_id}/events (store.RunEvents).
type RunEvents struct {
	RunID  string     `json:"run_id"`
	Events []RunEvent `json:"events"`
}

// MemoryEntry mirrors memory.ListEntry (internal/memory/palace.go).
type MemoryEntry struct {
	Path        string `json:"path"` // memory-relative; directories end with "/"
	Directory   bool   `json:"directory"`
	Description string `json:"description,omitempty"` // derived, not authoritative
	LastEdited  int64  `json:"last_edited,omitempty"` // unix seconds
}

// MemoryListing is GET /v1/memory/tree?revision=&dir= (memory.ListAt).
// Empty revision resolves the current HEAD;
// clients then pin the returned Revision for every further read.
type MemoryListing struct {
	Revision string        `json:"revision"`
	Dir      string        `json:"dir"`
	Index    *BoundedText  `json:"index,omitempty"` // the directory's MEMORY.md
	Entries  []MemoryEntry `json:"entries"`
	Total    int           `json:"total"`
}

// MemoryStats is GET /v1/memory/stats?revision= (engine.MemoryStats): read
// counts by note path for every current file of Revision, in path order.
// Days are the last 30 UTC calendar days, oldest first, zero filled.
type MemoryStats struct {
	Revision      string       `json:"revision"`
	TrackingSince int64        `json:"tracking_since"` // unix seconds
	Days          []MemoryDay  `json:"days"`
	Entries       []MemoryStat `json:"entries"`
	Total         int          `json:"total"`
}

type MemoryDay struct {
	Date  string `json:"date"` // YYYY-MM-DD, UTC
	Reads int64  `json:"reads"`
}

type MemoryStat struct {
	Path         string `json:"path"`
	Reads        int64  `json:"reads"`
	Reads7d      int64  `json:"reads_7d"`
	Reads30d     int64  `json:"reads_30d"`
	LastRead     int64  `json:"last_read,omitempty"`   // unix seconds
	LastEdited   int64  `json:"last_edited,omitempty"` // unix seconds
	AlwaysLoaded bool   `json:"always_loaded"`
}

// MemoryFile is GET /v1/memory/file?revision=&path= (memory.ReadAt).
// Content is untrusted Markdown; clients escape it.
type MemoryFile struct {
	Revision string      `json:"revision"`
	Path     string      `json:"path"`
	Content  BoundedText `json:"content"`
}

// MemoryHistory is GET /v1/memory/history?revision=&path=&cursor=&limit=
// (memory.HistoryAt): versions of one file reachable from Revision along first
// parents, newest first. Revision must still be reachable from main and path
// a file of it. NextCursor is opaque; it is stable for the pinned revision.
type MemoryHistory struct {
	Revision   string          `json:"revision"`
	Path       string          `json:"path"`
	Versions   []MemoryVersion `json:"versions"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// MemoryVersion is one commit that changed the file. Author is the commit
// author's name only; Message is clipped and stripped of control characters.
type MemoryVersion struct {
	Commit  string `json:"commit"`
	Parent  string `json:"parent,omitempty"`
	Time    int64  `json:"time"` // unix seconds, committer time
	Author  string `json:"author"`
	Message string `json:"message"`
	Change  string `json:"change"` // added | modified | deleted
}

// MemoryVersionPair is GET /v1/memory/version?revision=&commit=&path=
// (memory.VersionAt): the file at Commit beside the file at Commit's first
// parent. Commit must be reachable from Revision. Content is absent where the
// file did not exist; Previous is absent for the root commit. Content is
// untrusted Markdown; clients escape it.
type MemoryVersionPair struct {
	Revision string             `json:"revision"`
	Path     string             `json:"path"`
	Current  MemoryVersionSide  `json:"current"`
	Previous *MemoryVersionSide `json:"previous,omitempty"`
}

type MemoryVersionSide struct {
	Commit  string       `json:"commit"`
	Content *BoundedText `json:"content,omitempty"`
}

// ModelState is GET /v1/conversations/{id}/model (engine.ConversationModel,
// cmd/stead/model.go modelSelection). Applies is "next_run".
type ModelState struct {
	ConversationID string         `json:"conversation_id"`
	Effective      ModelSelection `json:"effective"`
	Default        ModelSelection `json:"default"`
	Applies        string         `json:"applies"`
}

// CatalogModel is one model of the daemon's pinned catalog (provider.Model,
// internal/provider/provider.go), loaded at runtime start.
type CatalogModel struct {
	Provider      string   `json:"provider"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"context_window"`
	Input         []string `json:"input"`
	Reasoning     bool     `json:"reasoning"`
	// ThinkingLevels are the accepted thinking values, lowest first
	// (provider.ThinkingLevels). Absent: not known to the daemon; the provider
	// validates a typed value on model.set or create.
	ThinkingLevels []string `json:"thinking_levels,omitempty"`
}

// ModelCatalog is GET /v1/models: engine.Models in catalog order, with their
// standard context windows (ContextSizes has a profile's). Metadata only; it does not prove credentials or account access.
type ModelCatalog struct {
	Models []CatalogModel `json:"models"`
}

// ContextSizes is GET and POST /v1/profiles/{p}/models/context: the context
// sizes of the models for this profile (/v1/models has the standard ones),
// without the CLI providers', which size their own. GET answers at once with
// the known sizes; with ?refresh=true it first asks the provider when they are
// old, which can take seconds and may fail without an error here.
type ContextSizes struct {
	Models []ContextSize `json:"models"`
}

// ContextSize is provider.ContextChoice. Sizes are tokens. Current applies to
// every conversation of the profile with this model from its next run; it is
// neither Standard nor Maximum when config.json contextWindows sets it.
type ContextSize struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Current  int    `json:"current"`
	Standard int    `json:"standard"`
	// Maximum is absent when no size above Standard is known: no choice.
	Maximum int `json:"maximum,omitempty"`
	// PriceAbove is the number of input tokens above which a request costs more
	// per token at API prices; PriceNote is a sentence with the factors.
	PriceAbove int    `json:"price_above,omitempty"`
	PriceNote  string `json:"price_note,omitempty"`
}

// ContextSizeChoice is the POST body; Size is "standard" or "maximum". It is
// idempotent and replaces a size from contextWindows.
type ContextSizeChoice struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Size     string `json:"size"`
}

// Event is one SSE frame on GET /v1/events?conversation_id=&after=.
// Seq is a per-daemon-instance ordering hint, not a durable replay position.
// Cursor is "<daemon_instance>:<seq>" and is also the SSE id field.
// Events are invalidations: clients fetch committed state after them.
type Event struct {
	Seq    int64  `json:"seq"`
	Cursor string `json:"cursor"`
	// ProfileID owns the event; empty only on resync, which is about the stream.
	ProfileID      string          `json:"profile_id,omitempty"`
	ConversationID string          `json:"conversation_id,omitempty"` // empty for profile-wide kinds
	Kind           string          `json:"kind"`
	At             *time.Time      `json:"at,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
}

// RunPayload is run.started and run.finished (Status set on finish).
// Notice, on run.finished only, marks a run that concerns the owner in the
// local chat: reply (a completed ordinary run's nonempty final answers there)
// or failed (a failed run that admitted direct local owner input). Resident
// replies are resident.reply events instead.
type RunPayload struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status,omitempty"`
	Notice     string `json:"notice,omitempty"`
	Background bool   `json:"background,omitempty"`
	// Failure and FailedModel are those of RunState, for a failed run.
	Failure     string `json:"failure,omitempty"`
	FailedModel string `json:"failed_model,omitempty"`
}

// MessagePayload is message.appended: a committed store.Message. ID is its
// message id; fetch History after the newest known id to read it.
type MessagePayload struct {
	ID         int64  `json:"id"`
	Role       string `json:"role"` // user|assistant|tool
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// ToolPayload is tool.started and tool.finished. Previews: may be lost; the
// committed tool message is the truth.
type ToolPayload struct {
	RunID      string `json:"run_id"`
	CallID     string `json:"call_id"`
	ToolName   string `json:"tool_name"`
	Status     string `json:"status,omitempty"` // finished only: ok|error|cancelled
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

// ChildPayload is child.changed: a tasks agent row changed.
type ChildPayload struct {
	ChildID  string `json:"child_id"`
	ParentID string `json:"parent_id"`
	Status   string `json:"status"`
}

// JobPayload is job.occurred.
type JobPayload struct {
	JobID        string `json:"job_id"`
	OccurrenceID string `json:"occurrence_id,omitempty"`
	Status       string `json:"status"`
	Background   bool   `json:"background,omitempty"`
}

// ShellPayload is shell.changed (processes.Event).
type ShellPayload struct {
	ShellID  string `json:"shell_id"`
	Status   string `json:"status"`
	Running  bool   `json:"running"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

// MemoryPayload is memory.committed (home-wide).
type MemoryPayload struct {
	Revision string `json:"revision"`
}

// InvalidatePayload is snapshot.invalidate: refetch the named sections
// (snapshot, work, kernel, shells, timings, model, context, conversations; the last one
// means the conversation list changed, for example after create). Empty
// Sections means all.
type InvalidatePayload struct {
	Reason   string   `json:"reason,omitempty"`
	Sections []string `json:"sections,omitempty"`
}

// ResyncPayload is resync: the cursor is unknown (restart, gap, slow reader).
// The server closes the stream after it; refetch everything, never resubmit.
type ResyncPayload struct {
	Reason string `json:"reason"`
}
