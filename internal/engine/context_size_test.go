package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func contextSizeEngine(t *testing.T, chosen map[string]int, complete reviewProvider) *Engine {
	t.Helper()
	e := modelSwitchEngine(t, complete)
	e.Memory = compactionMemory(t)
	e.Models = []provider.Model{{Provider: "kimi-coding", ID: "k3", ContextWindow: 40000, Input: []string{"text"}}}
	e.ContextSizes = provider.NewContextSizes(nil, chosen, e.Models, func(context.Context) (map[string]int, error) {
		return map[string]int{"kimi-coding/k3": 200000}, nil
	})
	e.PersistContextSize = func(string, int) error { return nil }
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	return e
}

// A choice during a run changes neither its requests nor its context budget;
// the next run has the smaller size and compacts the history that no longer fits.
func TestContextSizeAppliesFromTheNextRunAndCompactsWhatNoLongerFits(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var requests []provider.Request
	e = contextSizeEngine(t, map[string]int{"kimi-coding/k3": 200000}, func(ctx context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		if len(requests) == 1 {
			if _, err := e.SetContextSize("kimi-coding", "k3", ContextStandard); err != nil {
				t.Error(err)
			}
		}
		return provider.Result{Text: "answer"}, nil
	})
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var history []store.Message // about 96k estimated tokens
	for range 12 {
		history = append(history, store.Message{Role: "user", Text: strings.Repeat("u", 4000)}, store.Message{Role: "assistant", Text: strings.Repeat("a", 4000)})
	}
	if _, err = e.Store.AppendBatch(ctx, id, history); err != nil {
		t.Fatal(err)
	}

	steered := false
	next := func(_ context.Context, _ string, final bool) (bool, error) {
		again := final && !steered
		steered = steered || final
		return again, nil
	}
	if _, err = e.respondSteered(ctx, id, "first", nil, nil, "", next); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 {
		t.Fatalf("%d requests in the first run, want 2 without a summary", len(requests))
	}
	for i, r := range requests {
		if r.ContextWindow != 200000 || r.Purpose != "" {
			t.Fatalf("request %d of the run: window %d purpose %q", i, r.ContextWindow, r.Purpose)
		}
	}

	requests = nil
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	last := len(requests) - 1
	if last < 1 || requests[0].Purpose != "summary" || requests[last].Purpose != "" || len(requests[last].Messages) >= len(history) {
		t.Fatalf("the next run did not compact before its request: %d requests", len(requests))
	}
	for _, r := range requests {
		if r.ContextWindow != 0 { // the catalog's
			t.Fatalf("%q request has window %d", r.Purpose, r.ContextWindow)
		}
	}
	inspection, err := e.ContextInspection(ctx, id)
	if err != nil || inspection.Current.Budget.ContextTokens != 40000 {
		t.Fatalf("budget %+v %v", inspection.Current.Budget, err)
	}
}

func TestSetContextSize(t *testing.T) {
	ctx := context.Background()
	e := contextSizeEngine(t, nil, nil)
	saved := map[string]int{}
	var failure error
	e.PersistContextSize = func(key string, maximum int) error {
		if failure == nil {
			saved[key] = maximum
		}
		return failure
	}
	current := func(want int) {
		t.Helper()
		if got := e.Catalog()[0].ContextWindow; got != want || e.Models[0].ContextWindow != 40000 {
			t.Fatalf("catalog window %d, want %d; standard %d", got, want, e.Models[0].ContextWindow)
		}
	}
	current(40000)
	// Choosing asks no provider, so it cannot be slow; looking at the choices does.
	if _, err := e.SetContextSize("kimi-coding", "k3", ContextMaximum); !errors.Is(err, provider.ErrContextSize) {
		t.Fatal(err)
	}
	if known := e.ContextChoices(ctx, false); known[0].Maximum != 0 {
		t.Fatalf("%+v", known)
	}
	e.ContextChoices(ctx, true)
	choices, err := e.SetContextSize("kimi-coding", "k3", ContextMaximum)
	if want := []provider.ContextChoice{{Provider: "kimi-coding", Model: "k3", Current: 200000, Standard: 40000, Maximum: 200000}}; err != nil || !reflect.DeepEqual(choices, want) || saved["kimi-coding/k3"] != 200000 {
		t.Fatalf("%+v %v saved %v", choices, err, saved)
	}
	current(200000)

	for _, args := range [][3]string{{"kimi-coding", "k3", "huge"}, {"kimi-coding", "other", ContextMaximum}} {
		if _, err = e.SetContextSize(args[0], args[1], args[2]); !errors.Is(err, provider.ErrContextSize) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	failure = errors.New("disk full")
	if _, err = e.SetContextSize("kimi-coding", "k3", ContextStandard); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	current(200000)
}
