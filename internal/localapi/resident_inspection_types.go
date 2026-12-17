package localapi

import "time"

// ResidentInspection is GET /v1/profiles/{profile}/resident/inspection: the
// owner's read-only view of the Resident. It never builds context, calls a
// model or writes, and reads the same On, Stopping and Off. Without a cursor
// every section is set with the newest page of 25 runs and 25 folds; with
// runs_before or folds_before (at most one) only ResidentID and that page.
// It carries no message, fold, action or prompt text, no source IDs, names
// or input keys and no host paths; message IDs link into the Resident
// conversation. A profile without a Resident answers 404 not_found with
// Details reason ReasonNoResident.
type ResidentInspection struct {
	ResidentID  string                 `json:"resident_id"`
	Lifecycle   *InspectionLifecycle   `json:"lifecycle,omitempty"`
	Activity    *InspectionActivity    `json:"activity,omitempty"`
	Context     *InspectionContext     `json:"context"`
	Maintenance *InspectionMaintenance `json:"maintenance,omitempty"`
	Runs        *InspectionRunPage     `json:"runs,omitempty"`
	Folds       *InspectionFoldPage    `json:"folds,omitempty"`
}

// InspectionLifecycle is the mode and stop state, independent of activity.
// Finishing is true while this daemon drains a stop; Error is a fixed text
// after a failed drain.
type InspectionLifecycle struct {
	Mode      string     `json:"mode"`
	Epoch     int64      `json:"epoch"`
	OnSince   *time.Time `json:"on_since"`
	Finishing bool       `json:"finishing"`
	Error     string     `json:"error,omitempty"`
}

// InspectionActivity is the newest run, direct input and explicit action.
type InspectionActivity struct {
	LastRun    *InspectionRunMark `json:"last_run"`
	LastInput  *InspectionInput   `json:"last_input"`
	LastAction *InspectionAction  `json:"last_action"`
}

type InspectionRunMark struct {
	RunID      string     `json:"run_id"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// InspectionPoint is a message link and its time, null when unknown.
type InspectionPoint struct {
	MessageID int64      `json:"message_id"`
	At        *time.Time `json:"at"`
}

// InspectionContext is the last accepted layout; sizes are estimates.
// HistoryCount verbatim messages lie between HistoryFirstID and
// HistoryLastID (0 when there are none), with folds possibly between them.
// FoldedThrough is the last message of the newest selected fold: verbatim
// messages may come before it and fold gaps after it. Spans is the layout in
// order.
type InspectionContext struct {
	BuiltAt        *time.Time             `json:"built_at"`
	MemorySHA      string                 `json:"memory_sha"`
	PromptVersion  string                 `json:"prompt_version"`
	HistoryCount   int                    `json:"history_count"`
	HistoryFirstID int64                  `json:"history_first_id"`
	HistoryLastID  int64                  `json:"history_last_id"`
	FoldedThrough  *InspectionPoint       `json:"folded_through"`
	Folds          []InspectionLevelCount `json:"folds"`
	Spans          []InspectionSpan       `json:"spans"`
	OwnerAt        *time.Time             `json:"owner_at"`
	TurnAt         *time.Time             `json:"turn_at"`
	Budget         InspectionBudget       `json:"budget"`
}

// InspectionSpan is one stretch of the layout, oldest first: Kind
// "messages" is Messages verbatim messages from FromID through ThroughID
// (message IDs need not be consecutive); Kind "fold" is the selected fold
// FoldID of Level, which covers FromID through ThroughID.
type InspectionSpan struct {
	Kind      string `json:"kind"`
	FromID    int64  `json:"from_id"`
	ThroughID int64  `json:"through_id"`
	Messages  int    `json:"messages,omitempty"`
	FoldID    int64  `json:"fold_id,omitempty"`
	Level     int    `json:"level,omitempty"`
}

type InspectionLevelCount struct {
	Level int `json:"level"`
	Count int `json:"count"`
}

type InspectionBudget struct {
	ContextTokens        int    `json:"context_tokens"`
	ReservedOutputTokens int    `json:"reserved_output_tokens"`
	SafetyTokens         int    `json:"safety_tokens"`
	InputLimit           int    `json:"input_limit"`
	EstimatedInputTokens int    `json:"estimated_input_tokens"`
	EstimateBasis        string `json:"estimate_basis"`
	ByteInputTokens      int    `json:"byte_input_tokens"`
	MediaTokens          int    `json:"media_tokens"`
}

// InspectionMaintenance is fold usage per phase and model and cache
// maintenance, apart from conversation turns. Prewarm is the state:
// unsupported, retention_required, disabled, waiting, scheduled, warming,
// paused or off. PrewarmNext is the next planned request, null when none;
// PrewarmLimit is the owner's daily limit; PrewarmReason is empty or a fixed
// English text.
type InspectionMaintenance struct {
	Prewarm       string                 `json:"prewarm"`
	PrewarmUsage  InspectionPrewarmUsage `json:"prewarm_usage"`
	PrewarmNext   *time.Time             `json:"prewarm_next"`
	PrewarmLimit  int                    `json:"prewarm_limit"`
	PrewarmReason string                 `json:"prewarm_reason"`
	FoldUsage     []InspectionFoldUsage  `json:"fold_usage"`
}

// InspectionPrewarmUsage counts today's (UTC Day) cache maintenance requests.
// Tokens sum only the requests that reported usage; UnknownUsage counts
// those in flight or without a reply. A reported cache read is not a
// measured saving. LastOutcome is hit, miss, error, cancelled or unknown.
type InspectionPrewarmUsage struct {
	Day          string     `json:"day"`
	Attempts     int64      `json:"attempts"`
	Hits         int64      `json:"hits"`
	Errors       int64      `json:"errors"`
	Cancelled    int64      `json:"cancelled"`
	UnknownUsage int64      `json:"unknown_usage"`
	Input        int64      `json:"input"`
	CacheRead    int64      `json:"cache_read"`
	CacheWrite   int64      `json:"cache_write"`
	Output       int64      `json:"output"`
	LastAt       *time.Time `json:"last_at"`
	LastOutcome  string     `json:"last_outcome"`
}

// InspectionFoldUsage counts fold calls. Tokens sum only the ReportedCalls
// and are null when no call reported usage.
type InspectionFoldUsage struct {
	Phase         string            `json:"phase"`
	Model         string            `json:"model"`
	Calls         int64             `json:"calls"`
	Errors        int64             `json:"errors"`
	Cancelled     int64             `json:"cancelled"`
	UnknownUsage  int64             `json:"unknown_usage"`
	ReportedCalls int64             `json:"reported_calls"`
	DurationNS    int64             `json:"duration_ns"`
	Tokens        *InspectionTokens `json:"tokens"`
}

type InspectionTokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	Total      int64 `json:"total"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// InspectionRunPage is runs newest first. Pass NextBefore as runs_before for
// older runs; it is set only when HasMore.
type InspectionRunPage struct {
	Items      []InspectionRun `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextBefore int64           `json:"next_before,omitempty"`
}

// InspectionRun is one run of any origin. Times are null when unknown,
// FinishedAt while running. Usage covers the run's model calls.
type InspectionRun struct {
	RunID       string             `json:"run_id"`
	Status      string             `json:"status"`
	Reply       string             `json:"reply"`
	StartedAt   *time.Time         `json:"started_at"`
	FinishedAt  *time.Time         `json:"finished_at"`
	Inputs      []InspectionInput  `json:"inputs"`
	Final       *InspectionFinal   `json:"final"`
	Actions     []InspectionAction `json:"actions"`
	ModelCalls  int                `json:"model_calls"`
	ToolCalls   int                `json:"tool_calls"`
	FailedCalls int                `json:"failed_calls"`
	ModelNS     int64              `json:"model_ns"`
	ToolNS      int64              `json:"tool_ns"`
	Failure     string             `json:"failure,omitempty"`
	Usage       RunUsage           `json:"usage"`
}

// InspectionInput is an input row by source class. Audience and Outcome
// (replied, silent, unsent or the run status) are set on direct inputs.
type InspectionInput struct {
	MessageID int64      `json:"message_id"`
	At        *time.Time `json:"at"`
	Kind      string     `json:"kind,omitempty"`
	Via       string     `json:"via,omitempty"`
	Event     string     `json:"event,omitempty"`
	JobKind   string     `json:"job_kind,omitempty"`
	Audience  string     `json:"audience,omitempty"`
	Outcome   string     `json:"outcome,omitempty"`
}

// InspectionFinal is the run's final row. Empty means a silent final;
// TargetMessageID is the input it was selected for.
type InspectionFinal struct {
	MessageID       int64  `json:"message_id"`
	Empty           bool   `json:"empty"`
	TargetMessageID int64  `json:"target_message_id,omitempty"`
	Audience        string `json:"audience,omitempty"`
}

// InspectionAction is an explicit action, selected for publication, not
// proof of delivery.
type InspectionAction struct {
	Kind            string     `json:"kind"`
	Audience        string     `json:"audience"`
	TargetMessageID int64      `json:"target_message_id,omitempty"`
	At              *time.Time `json:"at"`
}

// InspectionFoldPage is fold records newest first. Pass NextBefore as
// folds_before for older records; it is set only when HasMore.
type InspectionFoldPage struct {
	Items      []InspectionFold `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextBefore int64            `json:"next_before,omitempty"`
}

// InspectionFold is a fold record without its text. Accepted means it is in
// the last accepted layout; a prepared record not yet shown is false.
type InspectionFold struct {
	ID        int64           `json:"id"`
	Level     int             `json:"level"`
	From      InspectionPoint `json:"from"`
	Through   InspectionPoint `json:"through"`
	TextBytes int             `json:"text_bytes"`
	Model     string          `json:"model"`
	CreatedAt *time.Time      `json:"created_at"`
	Accepted  bool            `json:"accepted"`
}
