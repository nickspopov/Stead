package tasks

import (
	"context"
	"errors"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

func TestEnqueueForResidentEpochRefusesAnotherEpoch(t *testing.T) {
	ctx := context.Background()
	s, _, modes := openFenced(t)
	owner := store.Source{Kind: "owner", Via: "local"}
	modes.set(true, 2)
	if _, err := s.EnqueueWithMode(input.WithResidentEpoch(ctx, 1), "res", "local:r-1", "hello", "follow_up", owner); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale epoch: %v", err)
	}
	if _, err := s.EnqueueWithMode(input.WithResidentEpoch(ctx, 1), "plain", "local:r-2", "hello", "follow_up", owner); !errors.Is(err, ErrFenced) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	a, err := s.EnqueueWithMode(input.WithResidentEpoch(ctx, 2), "res", "local:r-3", "hello", "follow_up", owner)
	if err != nil {
		t.Fatal(err)
	}
	var epoch int64
	var rows int
	if err = s.db.QueryRow(`SELECT epoch,(SELECT COUNT(*) FROM work) FROM work WHERE id=?`, a.ID).Scan(&epoch, &rows); err != nil || epoch != 2 || rows != 1 {
		t.Fatalf("admitted epoch %d rows %d err %v", epoch, rows, err)
	}
}
