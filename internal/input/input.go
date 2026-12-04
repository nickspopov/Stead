// Package input defines transport-neutral content admitted to the runtime.
package input

import "context"

type Attachment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Path  string `json:"path,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
}

type SteeringInput struct {
	InputKey    string
	Text        string
	Attachments []Attachment
	// Peer marks input from an allowed peer agent, not the owner.
	Peer bool
}

type peerKey struct{}

// WithPeer records whether the transport authenticated the sender of the
// input admitted with ctx as a peer agent rather than the owner. The input
// key stays the transport's durable correlation key either way.
func WithPeer(ctx context.Context, peer bool) context.Context {
	return context.WithValue(ctx, peerKey{}, peer)
}

// Peer reports what WithPeer recorded; false when nothing was.
func Peer(ctx context.Context) bool {
	peer, _ := ctx.Value(peerKey{}).(bool)
	return peer
}

type updateKey struct{}

// WithAttachmentUpdate records that the transport generated the input admitted
// with ctx to deliver files that arrived after the sender's message; it is not
// a request of its own.
func WithAttachmentUpdate(ctx context.Context, update bool) context.Context {
	return context.WithValue(ctx, updateKey{}, update)
}

// AttachmentUpdate reports what WithAttachmentUpdate recorded.
func AttachmentUpdate(ctx context.Context) bool {
	update, _ := ctx.Value(updateKey{}).(bool)
	return update
}
