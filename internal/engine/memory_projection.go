package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/memory"
)

type memoryConversationKey struct{}

const noMemoryNotice = "# Agent memory\nThis subagent runs with memory \"none\": committed memory is unavailable, and recall reads only this conversation. Work from the brief."

// memorySource serves the committed snapshot, or the notice for a memory "none" conversation.
type memorySource struct{ engine *Engine }

func (s memorySource) none(ctx context.Context) (bool, error) {
	id, _ := ctx.Value(memoryConversationKey{}).(string)
	if id == "" {
		return false, nil
	}
	return s.engine.memoryNone(ctx, id)
}

func (s memorySource) Snapshot(ctx context.Context) (memory.Snapshot, error) {
	snapshot, err := s.engine.Memory.Snapshot(ctx)
	if err != nil {
		return memory.Snapshot{}, err
	}
	none, err := s.none(ctx)
	if err != nil {
		return memory.Snapshot{}, err
	}
	if none {
		// The revision still pins the context manifest; the text replaces the snapshot.
		return memory.Snapshot{Revision: snapshot.Revision, Text: noMemoryNotice}, nil
	}
	return snapshot, nil
}

// SnapshotAt serves a pinned snapshot like Snapshot.
func (s memorySource) SnapshotAt(ctx context.Context, revision string) (memory.Snapshot, error) {
	snapshot, err := s.engine.Memory.SnapshotAt(ctx, revision)
	if err != nil {
		return memory.Snapshot{}, err
	}
	none, err := s.none(ctx)
	if err != nil {
		return memory.Snapshot{}, err
	}
	if none {
		return memory.Snapshot{Revision: snapshot.Revision, Text: noMemoryNotice}, nil
	}
	return snapshot, nil
}

func (s memorySource) Revision(ctx context.Context) (string, error) {
	return s.engine.Memory.Revision(ctx)
}
