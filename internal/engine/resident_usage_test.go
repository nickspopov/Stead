package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

func TestFoldUsageSeparatesMaintenanceFromConversation(t *testing.T) {
	ctx := t.Context()
	e, id, _ := harnessTestEngine(t, nil)
	u := provider.Usage{Input: 100, CacheRead: 60, CacheWrite: 10, Output: 5, TotalTokens: 175}
	for _, bg := range []bool{false, true, true} {
		if err := e.recordFoldUsage(ctx, id, "test/model", bg, time.Second, &u, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.recordFoldUsage(ctx, id, "test/model", true, time.Second, nil, errors.New("test")); err != nil {
		t.Fatal(err)
	}
	if err := e.recordFoldUsage(ctx, id, "test/model", true, time.Second, nil, context.Canceled); err != nil {
		t.Fatal(err)
	}
	var inline, bg foldUsage
	for phase, out := range map[string]*foldUsage{"inline": &inline, "background": &bg} {
		if err := e.readContinual(ctx, "resident/fold-usage/"+id+"/"+phase+"/test/model", out); err != nil {
			t.Fatal(err)
		}
	}
	if inline.Calls != 1 || inline.Tokens != u || bg.Calls != 4 || bg.Errors != 1 || bg.Cancelled != 1 || bg.UnknownUsage != 2 || bg.DurationNS != int64(4*time.Second) || bg.Tokens.TotalTokens != 350 || bg.Tokens.CacheRead != 120 {
		t.Fatal(inline, bg)
	}
	if anchor, err := e.Store.LatestModelUsage(ctx, id); err != nil || anchor.PromptTokens != 0 {
		t.Fatal(anchor, err)
	}
}
