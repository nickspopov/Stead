package localapi

import "time"

// Commands added for background work control (spec API-8).
const (
	// CommandAgentCancel stops one subagent (and its descendants) of the
	// command's conversation, which must be an ancestor of the child.
	CommandAgentCancel = "agent.cancel"
	// CommandQueueCancel cancels listed queued inputs that are still pending.
	CommandQueueCancel = "queue.cancel"
)

// AgentCancelPayload is agent.cancel (tasks.Service.Cancel). Receipt.Scope
// lists the child id; its descendants are cancelled with it.
type AgentCancelPayload struct {
	ChildID string `json:"child_id"`
}

// MaxQueueCancelIDs bounds queue.cancel.
const MaxQueueCancelIDs = 64

// QueueCancelPayload is queue.cancel. Only listed ids that are still pending
// are cancelled; Receipt.Detail is a JSON object mapping each id to
// QueueCancelled, QueueNotPending or QueueNotFound. It works with no active run.
type QueueCancelPayload struct {
	WorkIDs []string `json:"work_ids"`
}

// Per-id outcomes of queue.cancel.
const (
	QueueCancelled  = "cancelled"
	QueueNotPending = "not_pending"
	QueueNotFound   = "not_found"
)

// MaxQueuePreviewBytes bounds QueueItem.Preview.
const MaxQueuePreviewBytes = 200

// QueueItem is one admitted, not yet started input (tasks work row).
type QueueItem struct {
	WorkID    string      `json:"work_id"`
	Mode      string      `json:"mode"`
	Preview   BoundedText `json:"preview"`
	CreatedAt time.Time   `json:"created_at"`
}

// ProfileWork is GET /work: the subagent tree of every root that owns
// subagents, most recently spawned first. Agents across all trees are bounded
// by Limits.MaxWorkAgents.
type ProfileWork struct {
	Trees     []WorkTree `json:"trees"`
	Truncated bool       `json:"truncated,omitempty"`
}

// Owner attachments: POST /conversations/{id}/attachments with the raw bytes
// (at most MaxAttachmentBytes) as body, Content-Type the MIME and
// AttachmentNameHeader the display name, or POST .../attachments/path with a
// StagePathRequest. Staged files are referenced by InputPayload.AttachmentIDs;
// an unsent one is deleted 24 hours after staging. MaxInputAttachmentBytes
// bounds the inline images of one input only.
const (
	AttachmentNameHeader    = "X-Attachment-Name"
	MaxAttachmentBytes      = 5 << 20
	MaxInputAttachments     = 8
	MaxInputAttachmentBytes = 10 << 20
)

// StagedAttachment is the reply to an attachment upload.
type StagedAttachment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Bytes int    `json:"bytes"`
	// Path is the staged copy in the artifact directory.
	Path string `json:"path"`
	// Inline marks a decodable PNG/JPEG/GIF/WebP of at most 5 MiB: sent inline,
	// counted toward MaxInputAttachmentBytes and shown as an image.
	Inline bool `json:"inline,omitempty"`
}

// StagePathRequest is the body of POST /conversations/{id}/attachments/path:
// the daemon copies the local file at Path (absolute), whatever its size.
type StagePathRequest struct {
	Path string `json:"path"`
}
