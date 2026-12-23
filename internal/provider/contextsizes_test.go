package provider

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var sizesCatalog = []Model{
	{Provider: "openai-codex", ID: "a", ContextWindow: 272000, PriceTiers: []PriceTier{{Above: 272000, Input: 2, Output: 1.5}, {Above: 900000, Input: 4, Output: 4}}},
	{Provider: "openai-codex", ID: "b", ContextWindow: 872000},
	{Provider: "kimi-coding", ID: "k", ContextWindow: 262144},
	{Provider: ClaudeCLIProvider, ID: "opus", ContextWindow: 200000},
	{Provider: AgyProvider, ID: "g", ContextWindow: 200000, OwnsContext: true},
}

func TestContextSizesFollowThePublishedMaximumAndKeepHandMadeSizes(t *testing.T) {
	ctx := context.Background()
	answer, failure := map[string]int{}, errors.New("offline")
	sizes := NewContextSizes(map[string]int{"kimi-coding/k": 100000, ClaudeCLIProvider + "/opus": 5, AgyProvider + "/g": 50000},
		map[string]int{"openai-codex/a": 872000}, sizesCatalog, func(context.Context) (map[string]int, error) { return answer, failure })
	// Before and without an answer the stored maximum stands. Then the published
	// one is followed down and up; a failure, an answer without the model or with an
	// impossible size keeps the last one, and the standard size leaves no choice.
	for i, step := range []struct {
		published map[string]int
		err       error
		want      int
	}{
		{nil, failure, 872000},
		{map[string]int{"openai-codex/a": 400000}, nil, 400000},
		{nil, failure, 400000},
		{map[string]int{"openai-codex/x": 5}, nil, 400000},
		{map[string]int{"openai-codex/a": 1000000}, nil, 1000000},
		{map[string]int{"openai-codex/a": 872}, nil, 1000000},
		{map[string]int{"openai-codex/a": 272000}, nil, 0},
		{map[string]int{"openai-codex/a": 872000}, nil, 872000},
	} {
		answer, failure = step.published, step.err
		if err := sizes.Refresh(ctx, 0); !errors.Is(err, step.err) {
			t.Fatal(err)
		}
		if got := sizes.Window("openai-codex", "a"); got != step.want {
			t.Fatalf("step %d: window = %d, want %d", i, got, step.want)
		}
	}

	var got []int
	for _, m := range sizes.Apply(sizesCatalog) {
		got = append(got, m.ContextWindow)
	}
	if !reflect.DeepEqual(got, []int{872000, 872000, 100000, 200000, 200000}) || sizesCatalog[0].ContextWindow != 272000 {
		t.Fatalf("applied %v, catalog %+v", got, sizesCatalog[0])
	}
	if sizes.Window(ClaudeCLIProvider, "opus") != 0 || sizes.Window(AgyProvider, "g") != 50000 {
		t.Fatal("claude-cli takes no size; an agy size still reaches its requests")
	}
	var none *ContextSizes
	if none.Window("openai-codex", "a") != 0 || none.Refresh(ctx, 0) != nil || len(none.Choices()) != 0 || len(none.Apply(sizesCatalog)) != len(sizesCatalog) {
		t.Fatal("a nil ContextSizes changes something")
	}
}

func TestContextSizesRefreshOnlyWhenOld(t *testing.T) {
	calls := 0
	sizes := NewContextSizes(nil, nil, sizesCatalog, func(context.Context) (map[string]int, error) {
		calls++
		return map[string]int{"openai-codex/a": 872000}, nil
	})
	for _, age := range []time.Duration{time.Hour, time.Hour, 0} {
		if err := sizes.Refresh(context.Background(), age); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("%d lookups, want 2", calls)
	}
}

func TestContextSizesWaitingRefreshEndsWithItsContext(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	sizes := NewContextSizes(nil, map[string]int{"openai-codex/a": 872000}, sizesCatalog, func(context.Context) (map[string]int, error) {
		close(started)
		<-release
		return nil, errors.New("late")
	})
	done := make(chan error)
	go func() { done <- sizes.Refresh(context.Background(), 0) }()
	<-started
	// A lookup in progress holds up neither a run reading its size nor a caller that gives up.
	if got := sizes.Window("openai-codex", "a"); got != 872000 {
		t.Fatalf("window = %d", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sizes.Refresh(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(release)
	<-done
}

func TestContextSizesChoices(t *testing.T) {
	ctx := context.Background()
	sizes := NewContextSizes(map[string]int{"openai-codex/a": 600000, "kimi-coding/k": 100000}, nil, sizesCatalog, func(context.Context) (map[string]int, error) {
		return map[string]int{"openai-codex/a": 872000, "openai-codex/b": 872000}, nil
	})
	b := ContextChoice{Provider: "openai-codex", Model: "b", Current: 872000, Standard: 872000}
	hand := ContextChoice{Provider: "kimi-coding", Model: "k", Current: 100000, Standard: 262144}
	if got := sizes.Choices(); !reflect.DeepEqual(got, []ContextChoice{{Provider: "openai-codex", Model: "a", Current: 600000, Standard: 272000}, b, hand}) {
		t.Fatalf("before a lookup: %+v", got)
	}
	if err := sizes.Refresh(ctx, 0); err != nil {
		t.Fatal(err)
	}
	a := ContextChoice{Provider: "openai-codex", Model: "a", Current: 600000, Standard: 272000, Maximum: 872000,
		PriceAbove: 272000, PriceNote: "Above 272k input tokens, API prices are 2× for input and 1.5× for output."}
	// b's maximum is its standard size: nothing to choose.
	if got := sizes.Choices(); !reflect.DeepEqual(got, []ContextChoice{a, b, hand}) {
		t.Fatalf("%+v", got)
	}

	saved := -1
	save := func(maximum int) error { saved = maximum; return nil }
	if err := sizes.Choose("openai-codex", "a", true, func(int) error { return errors.New("disk full") }); err == nil || sizes.Window("openai-codex", "a") != 600000 {
		t.Fatalf("an unsaved choice was applied: %v", err)
	}
	for _, step := range []struct {
		maximum     bool
		saved, want int
	}{{true, 872000, 872000}, {false, 0, 272000}} {
		if err := sizes.Choose("openai-codex", "a", step.maximum, save); err != nil || saved != step.saved {
			t.Fatalf("saved %d: %v", saved, err)
		}
		if a.Current = step.want; !reflect.DeepEqual(sizes.Choices()[0], a) {
			t.Fatalf("after %v: %+v", step.maximum, sizes.Choices()[0])
		}
	}
	// Nothing is saved for a model without the size, or whose size Stead does not set.
	saved = -1
	for _, c := range []struct {
		provider, model string
		maximum         bool
	}{{"openai-codex", "b", true}, {"openai-codex", "missing", false}, {ClaudeCLIProvider, "opus", false}, {AgyProvider, "g", false}} {
		if err := sizes.Choose(c.provider, c.model, c.maximum, save); !errors.Is(err, ErrContextSize) || saved != -1 {
			t.Fatalf("%+v: saved %d, %v", c, saved, err)
		}
	}
}

func TestBridgeContextSizes(t *testing.T) {
	bridge := fakeBridge(t, `{"id":"request-1","ok":true,"result":[{"provider":"openai-codex","id":"a","maximum":872000},{"provider":"openai-codex","id":"b","maximum":0}]}`+"\n")
	if got, err := bridge.ContextSizes(context.Background()); err != nil || !reflect.DeepEqual(got, map[string]int{"openai-codex/a": 872000}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, result := range []string{`[]`, `{"text":"x"}`, `null`} {
		bridge = fakeBridge(t, `{"id":"request-1","ok":true,"result":`+result+`}`+"\n")
		if got, err := bridge.ContextSizes(context.Background()); err == nil {
			t.Fatalf("%s accepted: %v", result, got)
		}
	}
}

func TestSizeLabel(t *testing.T) {
	var got []string
	for _, n := range []int{8000, 262144, 272000, 872000, 1000000, 1048576, 1250000} {
		got = append(got, SizeLabel(n))
	}
	if s := strings.Join(got, " "); s != "8k 262k 272k 872k 1M 1M 1.2M" {
		t.Fatal(s)
	}
}
