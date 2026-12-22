package localapi

// Attention is what the owner has not seen of a root conversation on any
// device; the host derives it from its history and the owner's watermarks. A
// part is present only while something of its kind is unseen and names the
// newest such thing, so {} means nothing is. A conversation in Background has
// none. Due reminders are separate (Conversation.Reminders).
type Attention struct {
	// Reply is the newest unseen local reply: the final message of a run that
	// answered in the local chat and, in the Resident, the newest explicit
	// action. A part of it is 0 when nothing of that kind is unseen.
	Reply *ReplyMark `json:"reply,omitempty"`
	// FailedRun is the conversation's newest run when it failed or was interrupted.
	FailedRun string `json:"failed_run,omitempty"`
	// FailedJob is the position of the newest failed job occurrence.
	FailedJob int64 `json:"failed_job,omitempty"`
	// ReadFrom is the message id after which reading resumes; set with any other part.
	ReadFrom int64 `json:"read_from,omitempty"`
}

// SeenReport is POST /v1/conversations/{id}/seen: what a client showed the
// owner, named by the positions Attention gives. Each part is optional and only
// moves the owner's watermark forward, so a report may be late, repeated or
// out of order. A position the conversation does not have is ignored. In the
// Resident MessageID is a Chat final, never a raw Activity row. When something
// changed, every client gets snapshot.invalidate for conversations. The answer
// is SeenReply; an empty report only asks for it.
type SeenReport struct {
	MessageID int64  `json:"message_id,omitempty"`
	ActionSeq int64  `json:"action_seq,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	FailedJob int64  `json:"failed_job,omitempty"`
}

// SeenReply is what is still unseen after a SeenReport. LastRun is the newest
// run: with FailedRun empty it tells a seen failure from a superseded one.
type SeenReply struct {
	Attention Attention `json:"attention"`
	LastRun   string    `json:"last_run,omitempty"`
}
