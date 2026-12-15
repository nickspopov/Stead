package context

import (
	"context"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// After a compaction, builds and the next compaction read only the summary
// boundary and later rows, yet keep the first message as the summary start
// and the older request the earlier projection shows.
func TestCompactedProjectionReadsOnlyAfterBoundary(t *testing.T) {
	messages := []store.Message{{ID: 1, Role: "assistant", Text: strings.Repeat("a", 1100)}, {ID: 2, Role: "user", Text: "OWNER-REQUEST build the thing", Source: store.Source{Kind: "owner"}}}
	for i := int64(3); i <= 9; i++ {
		messages = append(messages, store.Message{ID: i, Role: "assistant", Text: strings.Repeat("a", 1100)})
	}
	state := &fakeState{messages: messages}
	var prompts []string
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		return "the summary", nil
	}, testConfig())
	ctx := context.Background()
	if _, err := m.Compact(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	state.fullReads = 0
	for i := int64(10); i <= 13; i++ {
		state.messages = append(state.messages, store.Message{ID: i, Role: "assistant", Text: strings.Repeat("b", 1100)})
	}
	built, err := m.Build(ctx, "a", "base")
	if err != nil || built.Manifest.SummaryThrough != 7 || len(built.History) != 6 || built.History[0].ID != 8 {
		t.Fatalf("build after compaction: %v %+v", err, built.Manifest)
	}
	again, err := m.Compact(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	second := state.summaries[1]
	if second.FromID != 1 || second.ThroughID != 11 || second.PreviousID != 1 || again.History[0].ID != 12 || state.fullReads != 0 {
		t.Fatalf("second summary %+v, tail from %d, full reads %d", second, again.History[0].ID, state.fullReads)
	}
	if !strings.Contains(again.System, "# Latest request [m2], verbatim from the owner") || strings.Contains(prompts[1], "[m7 ") || !strings.Contains(prompts[1], "[m8 ") {
		t.Fatalf("second compaction lost the request or reread covered history:\n%s", again.System)
	}
}
