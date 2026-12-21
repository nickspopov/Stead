package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func TestPrewarmOnlyEligibleCachedRequests(t *testing.T) {
	f := newWarmFixture(t)
	cfg := f.e.Config
	req := provider.Request{Provider: cfg.Provider, Model: cfg.Model, CacheRetention: "long", Conversation: f.id}
	state, err := f.e.Store.Resident(t.Context(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	result := provider.Result{PrewarmBinding: "test-binding", Usage: &provider.Usage{CacheWrite: 5000}}
	for _, model := range []string{"claude-opus-5-5", "claude-opus-5-6"} {
		r := req
		r.Model = model
		if got := f.e.prewarmRoute(r.Provider, r.Model, "long"); got != "available" {
			t.Fatalf("%s long route = %q, want available", model, got)
		}
		if got := f.e.prewarmRoute(r.Provider, r.Model, "short"); got != "retention_required" {
			t.Fatalf("%s short route = %q, want retention_required", model, got)
		}
		if f.e.warmCandidate(r, result, time.Now(), state, "rev", "", "") == nil {
			t.Fatalf("%s eligible request rejected", model)
		}
		u := result
		u.ServedModel = "claude-opus-5-5"
		if model == "claude-opus-5-5" {
			u.ServedModel = "claude-opus-5-6"
		}
		if f.e.warmCandidate(r, u, time.Now(), state, "rev", "", "") != nil {
			t.Fatalf("%s accepted mismatched served model %s", model, u.ServedModel)
		}
	}
	for _, tc := range []struct{ p, m string }{
		{"anthropic", "claude-opus-5"},
		{"anthropic", "claude-opus-5-7"},
		{"anthropic", "claude-sonnet-5"},
		{"openai-codex", "gpt-6.3-astra"},
		{"kimi-coding", "claude-opus-5-6"},
	} {
		if got := f.e.prewarmRoute(tc.p, tc.m, "long"); got != "unsupported" {
			t.Fatalf("prewarmRoute(%q, %q, long) = %q, want unsupported", tc.p, tc.m, got)
		}
	}
	for _, test := range []struct {
		name   string
		change func(*provider.Request, *provider.Result, *store.ResidentState)
	}{
		{"missing subscription binding", func(_ *provider.Request, u *provider.Result, _ *store.ResidentState) { u.PrewarmBinding = "" }},
		{"codex", func(r *provider.Request, _ *provider.Result, _ *store.ResidentState) {
			r.Provider = "openai-codex"
			r.Model = "gpt-6.3-astra"
		}},
		{"other model", func(r *provider.Request, _ *provider.Result, _ *store.ResidentState) { r.Model = "other" }},
		{"short", func(r *provider.Request, _ *provider.Result, _ *store.ResidentState) { r.CacheRetention = "short" }},
		{"disabled", func(_ *provider.Request, _ *provider.Result, s *store.ResidentState) { s.Settings.PrewarmMinutes = 0 }},
		{"no grant", func(_ *provider.Request, _ *provider.Result, s *store.ResidentState) {
			s.Settings.PrewarmDailyLimit = 0
		}},
		{"unknown", func(_ *provider.Request, u *provider.Result, _ *store.ResidentState) { u.Usage = nil }},
		{"different served model", func(_ *provider.Request, u *provider.Result, _ *store.ResidentState) { u.ServedModel = "other" }},
		{"small", func(_ *provider.Request, u *provider.Result, _ *store.ResidentState) {
			u.Usage = &provider.Usage{CacheRead: 1024}
		}},
		{"uncached tail", func(_ *provider.Request, u *provider.Result, _ *store.ResidentState) {
			u.Usage = &provider.Usage{CacheRead: 5000, Input: 2000}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, u, s := req, result, state
			test.change(&r, &u, &s)
			if f.e.warmCandidate(r, u, time.Now(), s, "rev", "", "") != nil {
				t.Fatal("retained ineligible request")
			}
		})
	}
}

func TestPrewarmStopsAfterMissFailureOrSleep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		age     time.Duration
		outcome string
		usage   provider.Usage
		err     error
	}{
		{"expired", 55 * time.Minute, "", provider.Usage{}, nil},
		{"clock moved back", -time.Second, "", provider.Usage{}, nil},
		{"provider failure", 45 * time.Minute, "error", provider.Usage{}, errors.New("private detail")},
		{"partial", 45 * time.Minute, "miss", provider.Usage{CacheRead: 5999}, nil},
		{"write", 45 * time.Minute, "miss", provider.Usage{CacheRead: 6000, CacheWrite: 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWarmFixture(t)
			if err := f.turn("hello"); err != nil {
				t.Fatal(err)
			}
			at := f.idleSince()
			now := at.Add(tc.age)
			f.p.warm = func(context.Context, provider.Request) (provider.Usage, error) { return tc.usage, tc.err }
			if err := f.tick(now); !errors.Is(err, tc.err) {
				t.Fatal(err)
			}
			if _, _, ok := f.retained(); ok {
				t.Fatal("retained after expiry or unsuccessful attempt")
			}
			if err := f.tick(now.Add(45 * time.Minute)); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.outcome != "" {
				want = 1
			}
			u, err := f.e.prewarmUsage(t.Context(), f.id, now)
			if err != nil || u.LastOutcome != tc.outcome || u.Attempts != int64(want) || f.warms() != want {
				t.Fatalf("usage %+v calls %d: %v", u, f.warms(), err)
			}
		})
	}
}

func TestPrewarmDailyGrantBoundsRepeatedHits(t *testing.T) {
	f := newWarmFixture(t)
	f.settings(func(s *store.ResidentSettings) { s.PrewarmDailyLimit = 1 })
	if err := f.turn("first"); err != nil {
		t.Fatal(err)
	}
	now := f.idleSince().Truncate(24 * time.Hour).Add(12 * time.Hour)
	f.e.mu.Lock()
	f.e.warm.at = now
	f.e.mu.Unlock()
	for n := 1; n <= 3; n++ {
		if err := f.tick(now.Add(time.Duration(n) * 45 * time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if f.warms() != 1 {
		t.Fatal(f.warms())
	}
	page, err := f.e.ResidentInspection(t.Context())
	if err != nil || page.Prewarm != "paused" || page.PrewarmUsage.Hits != 1 || page.PrewarmNext != nil {
		t.Fatalf("status %s usage %+v: %v", page.Prewarm, page.PrewarmUsage, err)
	}
}
