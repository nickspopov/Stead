package localapi

import "time"

// CommandContextCompact requests compaction; it starts when the conversation
// is idle. A settled receipt means requested, not compacted.
const CommandContextCompact = "context.compact"

// MaxCompactInstructionsBytes bounds CompactPayload.Instructions.
const MaxCompactInstructionsBytes = 4096

// CompactPayload is the payload of context.compact; Instructions is optional
// summary focus.
type CompactPayload struct {
	Instructions string `json:"instructions"`
}

// AppliesWouldLoadNow labels state computed now for a run started now, not
// evidence of what an earlier run used.
const AppliesWouldLoadNow = "would_load_now"

// RuntimeReport is GET …/conversations/{id}/runtime (engine runtime.info).
type RuntimeReport struct {
	ConversationID      string   `json:"conversation_id"`
	Applies             string   `json:"applies"`
	Product             string   `json:"product"`
	Provider            string   `json:"provider"`
	Model               string   `json:"model"`
	Thinking            string   `json:"thinking,omitempty"`
	OS                  string   `json:"os"`
	Architecture        string   `json:"architecture"`
	WorkingDirectory    string   `json:"working_directory"`
	Python              string   `json:"python"`
	Execution           string   `json:"execution"`
	ArtifactDirectory   string   `json:"artifact_directory,omitempty"`
	ProjectInstructions []string `json:"project_instructions"`
}

// SkillInfo mirrors skills.Skill without directories or Python manifests.
// Origin is shared, configured or project.
type SkillInfo struct {
	Name                   string `json:"name"`
	Description            string `json:"description"`
	Origin                 string `json:"origin"`
	Type                   string `json:"type"`
	Path                   string `json:"path"`
	DisableModelInvocation bool   `json:"disable_model_invocation,omitempty"`
	PythonImport           string `json:"python_import,omitempty"`
}

type SkillWarning struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// SkillList is GET …/skills?conversation_id=. Without a conversation it is the
// profile collection; with one it adds that conversation's project skills.
type SkillList struct {
	ConversationID string         `json:"conversation_id,omitempty"`
	Skills         []SkillInfo    `json:"skills"`
	Warnings       []SkillWarning `json:"warnings"`
}

// SkillFile is GET …/skills/{name}?conversation_id=: the SKILL.md text,
// bounded by MaxSkillBytes.
type SkillFile struct {
	Name    string      `json:"name"`
	Content BoundedText `json:"content"`
}

const MaxSkillBytes = 256 << 10

// MCPError is a safe diagnostic; it never carries credentials.
type MCPError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// MCPConnection mirrors mcp.Connection. Status is connected, pending,
// disabled or error.
type MCPConnection struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	VerifiedAt string    `json:"verified_at,omitempty"`
	ToolCount  int       `json:"tool_count"` // tools that are on
	ToolTotal  int       `json:"tool_total"` // all listed tools
	Revision   string    `json:"revision"`   // for a switch of the connection
	Error      *MCPError `json:"error,omitempty"`
}

// MCPConnectionList is GET …/mcp/connections: what is known, without
// contacting a server.
type MCPConnectionList struct {
	Connections []MCPConnection `json:"connections"`
}

// MCPTool mirrors mcp.OwnerTool. Effect is "reads", "changes" or "", when the
// server does not say; New means that the owner has not chosen about it.
type MCPTool struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	InputSchema  any    `json:"input_schema"`
	OutputSchema any    `json:"output_schema,omitempty"`
	Annotations  any    `json:"annotations,omitempty"`
	Group        string `json:"group,omitempty"`
	Effect       string `json:"effect,omitempty"`
	On           bool   `json:"on"`
	New          bool   `json:"new,omitempty"`
}

// MCPToolList is GET …/mcp/connections/{id}/tools. Listing tools contacts the
// server, so clients fetch it only when the owner looks at the connections.
type MCPToolList struct {
	ConnectionID string    `json:"connection_id"`
	Tools        []MCPTool `json:"tools"`
	Revision     string    `json:"revision"` // for a switch of a tool or group
}

// MCPSwitch is POST …/mcp/switch: one tool, one group or, with neither, the
// connection. With another Revision than the current one nothing changes and
// the answer is CodeConflict, so the same request never applies twice.
type MCPSwitch struct {
	Connection string `json:"connection"`
	Tool       string `json:"tool,omitempty"`
	Group      string `json:"group,omitempty"`
	On         bool   `json:"on"`
	Revision   string `json:"revision"`
}

// ContextBudget mirrors context.Budget. EstimateBasis is "reported" (the
// provider prompt size of a Resident's last accepted step), "usage" (last
// reported provider prompt size plus a byte estimate of later additions),
// "calibrated" (a new layout estimated using prior usage) or "bytes".
type ContextBudget struct {
	ContextTokens        int    `json:"context_tokens"`
	ReservedOutputTokens int    `json:"reserved_output_tokens"`
	SafetyTokens         int    `json:"safety_tokens"`
	InputLimit           int    `json:"input_limit"`
	EstimatedInputTokens int    `json:"estimated_input_tokens"`
	EstimateBasis        string `json:"estimate_basis"`
	// ImageTokensPerImage is the reserve for images without a fitted estimate.
	ImageTokensPerImage int `json:"image_tokens_per_image"`
	ImageBytes          int `json:"image_bytes"`
	ImageBytesLimit     int `json:"image_bytes_limit"`
	// Unbounded: the provider keeps and compacts the context itself, so the
	// input limit is not enforced and Stead does not compact it.
	Unbounded bool `json:"unbounded,omitempty"`
}

// ContextManifest is the projection a model request built now would use; for
// a Resident, its last accepted layout. Without folds SummaryThrough is the
// end of the cumulative summary. FoldCount counts the Resident's selected
// folds; with folds SummaryThrough ends the newest one, verbatim messages may
// precede it and HistoryCount counts them all.
type ContextManifest struct {
	MemorySHA      string `json:"memory_sha"`
	PromptVersion  string `json:"prompt_version"`
	HistoryCount   int    `json:"history_count"`
	SummaryThrough int64  `json:"summary_through"`
	FoldCount      int    `json:"fold_count"`
}

// CompactionAttempt mirrors context.CompactionAttempt. CompletedAt is absent
// for attempts recorded before completion times existed and for failures;
// FinishedAt (completed or failed) is absent for attempts recorded before it existed.
type CompactionAttempt struct {
	Status      string     `json:"status"`
	Kind        string     `json:"kind,omitempty"`
	Attempts    int        `json:"attempts"`
	Through     int64      `json:"through"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// ContextState is GET …/conversations/{id}/context. Pending and Status are
// the same fields as `stead context status` (engine.CompactionStatus); pending
// means requested and not yet applied.
type ContextState struct {
	ConversationID  string             `json:"conversation_id"`
	Budget          ContextBudget      `json:"budget"`
	CurrentManifest ContextManifest    `json:"current_manifest"`
	Pending         bool               `json:"pending"`
	Status          string             `json:"status"`
	LastAttempt     *CompactionAttempt `json:"last_attempt"`
	FinishedAt      *time.Time         `json:"finished_at,omitempty"` // last request resolved, completed or failed
}

// Usage is parsed from a model RunEvent detail. A nil cache field means the
// provider did not report it, never zero.
type Usage struct {
	Input      int  `json:"input"`
	Output     int  `json:"output"`
	CacheRead  *int `json:"cache_read,omitempty"`
	CacheWrite *int `json:"cache_write,omitempty"`
}

// RunUsage sums the usage of one run's model calls. ReportedCalls counts calls
// with usage; CacheReportedCalls those that also reported cache counters, and
// the cache sums cover only those calls.
type RunUsage struct {
	Input              int  `json:"input"`
	Output             int  `json:"output"`
	CacheRead          *int `json:"cache_read,omitempty"`
	CacheWrite         *int `json:"cache_write,omitempty"`
	ReportedCalls      int  `json:"reported_calls"`
	CacheReportedCalls int  `json:"cache_reported_calls"`
}
