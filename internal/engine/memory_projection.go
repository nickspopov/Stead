package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/memory"
)

type memoryConversationKey struct{}

const noMemoryNotice = "# Agent memory\nThis subagent runs with memory \"none\": committed memory is unavailable, and recall reads only this conversation. Work from the brief."

// memorySource serves the committed snapshot, or the notice for a memory "none" conversation.
type memorySource struct{ engine *Engine }

func (s memorySource) Snapshot(ctx context.Context) (memory.Snapshot, error) {
	e := s.engine
	snapshot, err := e.Memory.Snapshot(ctx)
	if err != nil {
		return memory.Snapshot{}, err
	}
	if id, _ := ctx.Value(memoryConversationKey{}).(string); id != "" {
		none, noneErr := e.memoryNone(ctx, id)
		if noneErr != nil {
			return memory.Snapshot{}, noneErr
		}
		if none {
			// The revision still pins the context manifest; the text replaces the snapshot.
			return memory.Snapshot{Revision: snapshot.Revision, Text: noMemoryNotice}, nil
		}
	}
	return snapshot, nil
}
