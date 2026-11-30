package tasks

import (
	"context"
	"testing"
)

func TestSubagentConfiguredDepthAndCountLimits(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(c *Config) { c.MaxDepth = 2; c.MaxAgents = 3 })
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := s.Spawn(ctx, child.ID, "nested", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spawn(ctx, nested.ID, "too-deep", "no"); err == nil {
		t.Fatal("depth limit ignored")
	}
	if _, err = s.Spawn(ctx, "root", "sibling", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spawn(ctx, "root", "over-count", "no"); err == nil {
		t.Fatal("count limit ignored")
	}
}
