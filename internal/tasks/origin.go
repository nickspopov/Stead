package tasks

import (
	"context"
	"sync"

	"github.com/nickspopov/stead/internal/store"
)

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

type runOriginKey struct{}

type runOrigin struct {
	conversation string
	mu           sync.Mutex
	request      string
}

// withRunOrigin marks ctx as the run of work in conversation that continues
// request ("" when none).
func withRunOrigin(ctx context.Context, conversation string, source store.Source) context.Context {
	return context.WithValue(ctx, runOriginKey{}, &runOrigin{conversation: conversation, request: sourceOrigin(source)})
}

// sourceOrigin is the request a work row continues, or admits itself.
func sourceOrigin(source store.Source) string {
	if source.OriginRequestID != "" {
		return source.OriginRequestID
	}
	return source.RequestID
}

func runOriginOf(ctx context.Context, conversation string) *runOrigin {
	o, ok := ctx.Value(runOriginKey{}).(*runOrigin)
	if !ok || o.conversation != conversation {
		return nil
	}
	return o
}

// RunOrigin reports the request that the run in ctx continues when that run
// belongs to conversation; "" when there is none or the run is mixed.
func RunOrigin(ctx context.Context, conversation string) string {
	o := runOriginOf(ctx, conversation)
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.request
}

// absorb records that the run took in input continuing request. It reports
// whether that input made the run, attributed until now, mixed.
func (o *runOrigin) absorb(request string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.request == "" || o.request == request {
		return false
	}
	o.request = ""
	return true
}
