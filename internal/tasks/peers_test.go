package tasks

import (
	"context"
	"testing"
)

func TestSameHomeRootPeerSendObserveFamilyAndNoChildEscape(t *testing.T) {
	ctx := context.Background()
	roots := map[string]bool{"root-a": true, "root-b": true}
	callbacks := 0
	s := openTest(t, newFake(), func(config *Config) {
		config.RootPeers = func(_ context.Context, a, b string) (bool, error) { callbacks++; return roots[a] && roots[b], nil }
		config.ListRootPeers = func(_ context.Context, viewer string) ([]string, error) {
			return []string{"root-a", "root-b", "missing", "root-b"}, nil
		}
	})
	child, err := s.Spawn(ctx, "root-a", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := s.Spawn(ctx, "root-a", "sibling", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "root-a", "root-b", "root-message", "synthetic peer message"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Observe(ctx, "root-a", "root-b"); err != nil {
		t.Fatal(err)
	}
	family, err := s.Family(ctx, "root-a")
	if err != nil || len(family) != 3 {
		t.Fatalf("root family %+v %v", family, err)
	}
	if _, err = s.Send(ctx, "root-a", "missing", "unknown", "no"); err == nil {
		t.Fatal("unknown root accepted")
	}
	if _, err = s.Observe(ctx, "missing", "root-b"); err == nil {
		t.Fatal("unknown viewer accepted")
	}
	before := callbacks
	if _, err = s.Send(ctx, child.ID, "root-b", "escape", "no"); err == nil {
		t.Fatal("child escaped to root peer")
	}
	if _, err = s.Observe(ctx, child.ID, "root-b"); err == nil {
		t.Fatal("child observed unrelated peer")
	}
	if callbacks != before {
		t.Fatal("child status was delegated to root callback")
	}
	if _, err = s.Send(ctx, child.ID, sibling.ID, "sibling", "yes"); err != nil {
		t.Fatal(err)
	}
	roots["root-b"] = false // catalog tombstone/deleting validation
	if _, err = s.Send(ctx, "root-a", "root-b", "deleted", "no"); err == nil {
		t.Fatal("deleted root accepted")
	}
}
