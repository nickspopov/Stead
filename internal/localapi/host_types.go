package localapi

import "time"

// HostResources is GET /v1/host/resources: CPU and memory of the daemon and
// the processes it started, sampled on request (capability "host.resources").
type HostResources struct {
	SampledAt time.Time `json:"sampled_at"`
	Status    string    `json:"status"`           // HostStatus*
	Reason    string    `json:"reason,omitempty"` // bounded, for partial/unavailable
	// CPUPercent sums the rows with a value; nil when no row has a previous sample.
	CPUPercent *float64      `json:"cpu_percent"`
	RSSBytes   int64         `json:"rss_bytes"`
	Processes  int           `json:"processes"` // counted before truncation
	Kernels    int           `json:"kernels"`
	Rows       []HostProcess `json:"rows"` // at most MaxHostRows, sorted by RSS desc
	Truncated  bool          `json:"truncated,omitempty"`
}

// HostProcess is one measured process. Name is the executable base name. No row
// carries arguments, environment values or a command line (see Command).
type HostProcess struct {
	PID            int    `json:"pid"`
	PPID           int    `json:"ppid"`
	Role           string `json:"role"` // HostRole*
	Name           string `json:"name"`
	ProfileID      string `json:"profile_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	ShellID        string `json:"shell_id,omitempty"`
	// ConversationTitle names the conversation (or subagent) that owns a kernel or shell row.
	ConversationTitle string `json:"conversation_title,omitempty"`
	// Command labels a shell row from a fixed table of known programs and
	// their subcommands ("go test", "npm run"), else the process name if that
	// is in the table, else "command" (hostres.ShellLabel). Never a script
	// name, an argument or an assigned value.
	Command string `json:"command,omitempty"`
	// CPUPercent is cumulative CPU time over wall time since the previous
	// sample (100 = one core); nil on the process's first sample.
	CPUPercent *float64  `json:"cpu_percent"`
	RSSBytes   int64     `json:"rss_bytes"`
	StartedAt  time.Time `json:"started_at"`
}

const (
	HostStatusOK          = "ok"
	HostStatusPartial     = "partial"
	HostStatusUnavailable = "unavailable"

	HostRoleDaemon   = "daemon"
	HostRoleKernel   = "kernel"
	HostRoleProvider = "provider"
	HostRoleShell    = "shell"
	HostRoleMCP      = "mcp"
	HostRoleOther    = "other"

	MaxHostRows = 100
)
