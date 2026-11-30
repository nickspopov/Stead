package tasks

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestClaimBusyRetryOrdering(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	parent, err := s.Enqueue(ctx, "parent", "parent-event", "busy parent", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.claim(ctx)
	if err != nil || claimed.id != parent.ID {
		t.Fatalf("initial claim = %+v, %v", claimed, err)
	}
	child, err := s.Enqueue(ctx, "child", "child-task", "child task", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.requeueBusy(ctx, claimed); err != nil {
		t.Fatal(err)
	}
	later, err := s.Enqueue(ctx, "later", "later-task", "later fresh work", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	// Model a cooldown that expired before the next claim, without sleeping:
	// parent.created < child.created < parent.available < later.created < now.
	// The child must win even though the parent is eligible again. The retry
	// must then precede later fresh work (whose available_ns defaults to zero).
	for _, row := range []struct {
		id                 string
		created, available int64
	}{{parent.ID, 1, 3}, {child.ID, 2, 0}, {later.ID, 4, 0}} {
		if _, err := s.db.ExecContext(ctx, `UPDATE work SET created_ns=?,available_ns=? WHERE id=?`, row.created, row.available, row.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{child.ID, parent.ID, later.ID} {
		got, err := s.claim(ctx)
		if err != nil || got.id != want {
			t.Fatalf("claim = %q, %v; want %q", got.id, err, want)
		}
	}
}

func TestClaimOrderingEligibilityAndTies(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	future := time.Now().Add(24 * time.Hour).UnixNano()
	// Fixed IDs make equal-priority ordering independent of random admission IDs.
	for _, row := range []struct {
		id                 string
		created, available int64
	}{
		{"future", 1, future},
		{"fresh-b", 3, 0},
		{"retry", 2, 3},
		{"fresh-a", 3, 0},
		{"old-fresh", 1, 0},
	} {
		admission, err := s.Enqueue(ctx, row.id, row.id, "synthetic", store.Source{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE work SET id=?,created_ns=?,available_ns=? WHERE id=?`, row.id, row.created, row.available, admission.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"old-fresh", "retry", "fresh-a", "fresh-b"} {
		got, err := s.claim(ctx)
		if err != nil || got.id != want {
			t.Fatalf("claim = %q, %v; want %q", got.id, err, want)
		}
	}
	if _, err := s.claim(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("future cooldown must remain ineligible: %v", err)
	}
}
