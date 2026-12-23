package tui

// English UI labels. Identifiers, IDs and tool names stay as they are.
const (
	labelHome          = "Home"
	labelConversations = "Conversations"
	labelWork          = "Work"
	labelMemory        = "Memory"
	labelHealth        = "Health"

	labelConnecting   = "connecting…"
	labelReconnecting = "reconnecting…"
	labelConnected    = "connected"

	labelLocal = "local"
	labelSlack = "Slack"
	labelChild = "subagent"

	labelSlackLocal    = "Slack conversation · replies here stay local"
	labelChildReadOnly = "Subagent: read-only."

	// labelStopScope is the truthful scope of conversation.stop (Engine.Cancel).
	labelStopScope = "Stop the conversation: active run, queued work, goal, and non-persistent shells."
	labelStopKeeps = "Not affected: persistent shells, schedules, other conversations, and subagents."
)

var sectionLabels = [...]string{labelHome, labelConversations, labelWork, labelMemory, labelHealth}

var runStatusLabels = map[string]string{
	"running":     "in progress",
	"completed":   "completed",
	"failed":      "failed",
	"cancelled":   "stopped",
	"interrupted": "interrupted",
}

var stopScopeLabels = map[string]string{
	"active_run":            "active run",
	"queued_work":           "queued work",
	"goal":                  "goal",
	"non_persistent_shells": "non-persistent shells",
}

func statusLabel(status string) string {
	if label, ok := runStatusLabels[status]; ok {
		return label
	}
	return status
}

func originLabel(origin string) string {
	switch origin {
	case "local":
		return labelLocal
	case "slack":
		return labelSlack
	case "child":
		return labelChild
	}
	return origin
}

var helpLines = []string{
	"1–5          sections: Home, Conversations, Work, Memory, Health",
	"Tab          next pane (list → detail → input)",
	"j/k, ↑/↓     move; PgUp/PgDn scroll",
	"Enter        open; in a conversation, expand/collapse a python step",
	"e            expand or collapse all steps",
	"/            filter the list; Esc clears it",
	"n            new local conversation: name, working directory, model",
	"m            change the conversation model (applies from the next run)",
	"x            stop the conversation (shows what will be stopped)",
	"r            refresh; in Memory, switch to the new revision",
	"[            load earlier messages",
	"?            help; q quit; Ctrl+C quits from anywhere",
	"",
	"Input: Enter sends (steers the run while one is active),",
	"       Ctrl+F queues it after the current work,",
	"       Alt+Enter or Ctrl+J inserts a newline, Esc leaves the input.",
	"       /goal and what must be true sets a goal; /goal shows it,",
	"       /goal pause, /goal resume and /goal clear act on it.",
}
