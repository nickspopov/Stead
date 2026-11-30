package tasks

import "context"

type runDestinationKey struct{}

type runDestination struct{ conversation, destination string }

// WithRunDestination marks ctx as the run of a work row in conversation whose
// answer goes to destination ("" keeps it local). Work that run creates for
// its own conversation inherits that destination instead of resolving it anew.
func WithRunDestination(ctx context.Context, conversation, destination string) context.Context {
	return context.WithValue(ctx, runDestinationKey{}, runDestination{conversation, destination})
}

// RunDestination reports the destination of the run in ctx when that run
// belongs to conversation.
func RunDestination(ctx context.Context, conversation string) (string, bool) {
	d, ok := ctx.Value(runDestinationKey{}).(runDestination)
	if !ok || d.conversation != conversation {
		return "", false
	}
	return d.destination, true
}
