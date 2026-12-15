package localapi

// ResidentHeartbeatRequest is POST /v1/profiles/{profile}/resident/heartbeat.
// It schedules one new heartbeat of the Resident ID while it is On at Epoch;
// the first occurrence is due after IntervalSeconds, never at once. RequestID
// makes the request idempotent, also across a restart: a repeat with the same
// payload answers the same job without creating another, a repeat with another
// payload is 409 conflict. Not On is 403 read_only; another ID or epoch is 409
// stale_target. Pause, resume and cancel use the job.* commands.
type ResidentHeartbeatRequest struct {
	ID              string `json:"id"`
	Epoch           int64  `json:"epoch"`
	RequestID       string `json:"request_id"`
	Name            string `json:"name"`
	Prompt          string `json:"prompt"`
	IntervalSeconds int64  `json:"interval_seconds"`
	Confirm         bool   `json:"confirm"`
}

// ResidentHeartbeatReply names the scheduled job.
type ResidentHeartbeatReply struct {
	JobID string `json:"job_id"`
}

// Bounds of ResidentHeartbeatRequest.IntervalSeconds.
const (
	ResidentHeartbeatMinSeconds = 60
	ResidentHeartbeatMaxSeconds = 7 * 24 * 60 * 60
)
