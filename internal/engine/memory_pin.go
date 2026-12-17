package engine

import (
	"context"
	"sync"

	"github.com/nickspopov/stead/internal/memory"
)

type memoryPinKey struct{}

// memoryPin is one model step's memory view: the revision its context was
// built from plus the step's own commits, so reads see the step's writes.
type memoryPin struct {
	mu   sync.Mutex
	view memory.View
}

func (p *memoryPin) get() memory.View {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.view
}

// memoryView is the current step's view, or current main outside a step.
func (e *Engine) memoryView(ctx context.Context) (memory.View, error) {
	if pin, ok := ctx.Value(memoryPinKey{}).(*memoryPin); ok {
		return pin.get(), nil
	}
	revision, err := e.Memory.Revision(ctx)
	return memory.Pinned(revision), err
}

// pinnedCommit runs commit and records it in the step's view. Holding the pin
// across the commit applies concurrent writes of one step in commit order.
func pinnedCommit(ctx context.Context, commit func() (string, error), apply func(memory.View, string) memory.View) (string, error) {
	pin, ok := ctx.Value(memoryPinKey{}).(*memoryPin)
	if !ok {
		return commit()
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	revision, err := commit()
	if err == nil {
		pin.view = apply(pin.view, revision)
	}
	return revision, err
}
