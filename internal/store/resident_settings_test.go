package store

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestUpdateResidentSettingsComparesAndSwaps(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateResidentSettings(ctx, conversation(t, s), 1, DefaultResidentSettings(), DefaultResidentSettings()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	// A row written before mergeFanIn and selfManagement existed decodes with
	// them zero and still matches.
	legacy := `{"prompt":"old","agreement":false,"budgetTokens":120000,"tailTokens":24000,"segmentTokens":16000,"foldTokens":2000,"instructions":{"communication":true,"folding":true,"recall":true,"memory":true,"heartbeat":true}}`
	if _, err = s.db.Exec("UPDATE resident SET settings=?", legacy); err != nil {
		t.Fatal(err)
	}
	state, err := s.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := state.Settings
	next.TailTokens = 9000
	for name, attempt := range map[string]struct {
		epoch    int64
		expected ResidentSettings
		next     ResidentSettings
	}{
		"stale epoch":    {2, state.Settings, next},
		"stale settings": {1, next, next},
		"invalid":        {1, state.Settings, func() ResidentSettings { bad := next; bad.TailTokens = bad.BudgetTokens; return bad }()},
	} {
		if err = s.UpdateResidentSettings(ctx, id, attempt.epoch, attempt.expected, attempt.next); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _ := s.Resident(ctx, id); got.Settings != state.Settings {
			t.Fatalf("%s changed settings: %+v", name, got.Settings)
		}
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		handle := s
		if i%2 == 1 {
			handle = other
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mine := next
			mine.SegmentTokens = 10000 + i
			results <- handle.UpdateResidentSettings(ctx, id, 1, state.Settings, mine)
		}(i)
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrInvalidState) {
			t.Fatal(err)
		}
	}
	got, err := s.Resident(ctx, id)
	if err != nil || won != 1 || got.Settings.TailTokens != 9000 || got.Settings.SegmentTokens < 10000 {
		t.Fatalf("concurrent writers: %d won, %+v %v", won, got.Settings, err)
	}
	if err = s.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateResidentSettings(ctx, id, 1, got.Settings, next); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("stopping: %v", err)
	}
}
