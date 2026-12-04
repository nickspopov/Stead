package context

import (
	"context"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestEstimateBasisFollowsReportedUsage(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: "one"}, {ID: 2, Role: "assistant", Text: "two"}, {ID: 3, Role: "user", Text: "three"}}}
	cfg := testConfig()
	cfg.Model = "p/m"
	cfg.TailTokens = 50
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "short summary", nil }, cfg)
	build := func(want string) Budget {
		t.Helper()
		built, err := m.Build(ctx, "a", "base")
		if err != nil {
			t.Fatal(err)
		}
		if b := built.Manifest.Budget; b.EstimateBasis != want || want == "bytes" && b.EstimatedInputTokens != b.ByteInputTokens {
			t.Fatalf("basis %#v, want %s", b, want)
		}
		return built.Manifest.Budget
	}
	appendMessage := func(id int64, role string) {
		state.messages = append(state.messages, store.Message{ID: id, Role: role, Text: "appended"})
	}
	lastBuilt := func() int64 {
		manifest, err := m.LastManifest(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		return manifest.BuiltNS
	}

	first := build("bytes") // no usage yet
	state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 50, StartedNS: lastBuilt() + 1}
	appendMessage(4, "assistant")
	second := build("usage")
	if second.EstimatedInputTokens != 50+second.ByteInputTokens-first.ByteInputTokens {
		t.Fatalf("usage estimate %#v after %#v", second, first)
	}
	// The call for the second build is in flight or failed: carry its estimate forward.
	appendMessage(5, "user")
	third := build("usage")
	if third.EstimatedInputTokens != second.EstimatedInputTokens+third.ByteInputTokens-second.ByteInputTokens {
		t.Fatalf("carried estimate %#v after %#v", third, second)
	}
	state.usage = store.ModelUsage{Model: "p/other", PromptTokens: 50, StartedNS: lastBuilt() + 1}
	build("bytes") // model switch
	state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 60, StartedNS: lastBuilt() + 1}
	build("usage") // first reported call of the new model
	compacted, err := m.Compact(ctx, "a", "base")
	if err != nil || compacted.Manifest.SummaryThrough == 0 || compacted.Manifest.Budget.EstimateBasis != "bytes" {
		t.Fatalf("compaction %#v %v", compacted.Manifest, err)
	}
	build("bytes") // the projection was rewritten after the last reported call
}
