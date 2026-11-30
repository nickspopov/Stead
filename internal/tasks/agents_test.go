package tasks

import (
	"context"
	"testing"
)

func TestFamilyObservationSiblingMessageProgressAndScope(t *testing.T) {
	ctx := context.Background()
	notifications := 0
	s := openTest(t, newFake(), func(config *Config) {
		config.NotifyProgress = func(_ context.Context, parent, child, text string) error {
			notifications++
			if parent != "root" || text != "research complete" {
				t.Fatalf("wrong progress destination %q %q", parent, text)
			}
			return nil
		}
	})
	first, err := s.Spawn(ctx, "root", "first", "first prompt")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Spawn(ctx, "root", "second", "second prompt")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := s.Spawn(ctx, first.ID, "nested", "nested prompt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, first.ID, second.ID, "sibling", "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, nested.ID, second.ID, "uncle", "no"); err == nil {
		t.Fatal("non-family send accepted")
	}
	if err = s.Progress(ctx, first.ID, "research complete"); err != nil {
		t.Fatal(err)
	}
	if err = s.Progress(ctx, first.ID, "latest progress"); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("progress notification flood: %d", notifications)
	}
	observed, err := s.Observe(ctx, second.ID, first.ID)
	if err != nil || observed.Progress != "latest progress" {
		t.Fatalf("progress %+v %v", observed, err)
	}
	if _, err = s.Observe(ctx, "other", first.ID); err == nil {
		t.Fatal("unrelated observe accepted")
	}
	if _, err = s.Observe(ctx, "root", nested.ID); err == nil {
		t.Fatal("grandchild observe accepted")
	}
	family, err := s.Family(ctx, first.ID)
	if err != nil || len(family) != 3 {
		t.Fatalf("family %+v %v", family, err)
	}
	if err = s.Progress(ctx, "root", "root note"); err == nil {
		t.Fatal("root stored as child")
	}
	if err = s.Cancel(ctx, "root", first.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Progress(ctx, first.ID, "after cancellation"); err == nil {
		t.Fatal("cancelled progress accepted")
	}
	if _, err = s.Send(ctx, second.ID, first.ID, "cancelled", "no"); err == nil {
		t.Fatal("cancelled send accepted")
	}
}
