package localapi

// Job control and rename commands. job.* commands carry no conversation_id:
// a job is profile-wide; the receipt names the job's conversation.
const (
	CommandJobPause               = "job.pause"
	CommandJobResume              = "job.resume"
	CommandJobCancel              = "job.cancel"
	CommandConversationRename     = "conversation.rename"
	CommandConversationBackground = "conversation.background"
)

// JobControlPayload is the payload of job.pause, job.resume and job.cancel.
// job.cancel cancels the schedule and its queued occurrences, not a running one.
type JobControlPayload struct {
	JobID string `json:"job_id"`
}

// RenamePayload is conversation.rename; only local roots are renamable.
type RenamePayload struct {
	Name string `json:"name"`
}

type BackgroundPayload struct {
	Background bool `json:"background"`
}

// OccurrenceList is GET …/jobs/{id}/occurrences, newest first, at most
// MaxPageRows. Status is the work state (pending = admitted, running,
// completed/failed = executed, skipped, cancelled); DeliveryStatus is
// separate and empty when nothing is delivered.
type OccurrenceList struct {
	JobID       string       `json:"job_id"`
	Occurrences []Occurrence `json:"occurrences"`
	Truncated   bool         `json:"truncated,omitempty"`
}

// SearchHit is one message of GET …/search?q=&limit=. Snippet is a bounded
// window of the message text around the first match.
type SearchHit struct {
	ConversationID string      `json:"conversation_id"`
	MessageID      int64       `json:"message_id"`
	Role           string      `json:"role"`
	Snippet        BoundedText `json:"snippet"`
}

// SearchResults lists literal (ASCII case-insensitive) message-text matches
// across all conversations of the profile, newest first.
type SearchResults struct {
	Query string      `json:"query"`
	Hits  []SearchHit `json:"hits"`
}

// MemoryMatch is one committed memory file matching the query. Snippet is a
// matching line as memory.search clips it, empty for a match only in the path;
// its Bytes and Truncated describe that excerpt, not the file.
type MemoryMatch struct {
	Path    string      `json:"path"`
	Snippet BoundedText `json:"snippet"`
}

// MemorySearchResults is GET …/memory/search?q=&revision= at one revision.
type MemorySearchResults struct {
	Revision string        `json:"revision"`
	Query    string        `json:"query"`
	Matches  []MemoryMatch `json:"matches"`
}
