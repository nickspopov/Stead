package tasks

import (
	"context"
	"testing"
)

type cancellationEngine struct {
	*fakeEngine
	cancelled []string
}

func (e *cancellationEngine) Cancel(id string) error {
	e.cancelled = append(e.cancelled, id)
	return nil
}

func TestCancelInvokesEngineCleanupForEntireSubtree(t *testing.T) {
	ctx := context.Background()
	engine := &cancellationEngine{fakeEngine: newFake()}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	first, err := s.Spawn(ctx, "root", "first", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := s.Spawn(ctx, first.ID, "nested", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, "root", first.ID); err != nil {
		t.Fatal(err)
	}
	if len(engine.cancelled) != 2 {
		t.Fatalf("engine cleanup not cascaded %+v", engine.cancelled)
	}
	got := map[string]bool{}
	for _, id := range engine.cancelled {
		got[id] = true
	}
	if !got[first.ID] || !got[nested.ID] {
		t.Fatalf("wrong cancelled owners %+v", got)
	}
}
