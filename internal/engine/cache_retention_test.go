package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nickspopov/stead/internal/harness"
)

func TestCacheRetentionPrecedenceConversationRoleHome(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	effective := func(id string) string {
		t.Helper()
		config, err := e.modelConfig(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return config.CacheRetention
	}
	set := func(id, value string) cacheRetentionState {
		t.Helper()
		raw, err := e.capability(ctx, id, "cache.retention", json.RawMessage(`{"retention":"`+value+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		var state cacheRetentionState
		if err = json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if got := effective(parent); got != "long" {
		t.Fatalf("empty home default must be long, got %q", got)
	}
	e.Config.CacheRetention = "none"
	if got := effective(parent); got != "none" {
		t.Fatalf("home default %q", got)
	}

	harnessCall(t, e, parent, "harness.create", map[string]any{"entry": harness.Entry{ID: "worker", Kind: harness.Subagent, Title: "Worker", Content: "Work.", CacheRetention: "long"}})
	roleChild, err := spawnWithRole(t, e, parent, `{"name":"w","prompt":"x","role":"worker"}`)
	if err != nil {
		t.Fatal(err)
	}
	plainChild, err := spawnWithRole(t, e, parent, `{"name":"p","prompt":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	spawnChild, err := spawnWithRole(t, e, parent, `{"name":"s","prompt":"x","role":"worker","cache_retention":"short"}`)
	if err != nil {
		t.Fatal(err)
	}
	if effective(roleChild.ID) != "long" || effective(plainChild.ID) != "none" || effective(spawnChild.ID) != "short" {
		t.Fatalf("role child %q, plain child inherits parent %q, spawn argument beats role %q", effective(roleChild.ID), effective(plainChild.ID), effective(spawnChild.ID))
	}
	if _, err = spawnWithRole(t, e, parent, `{"name":"bad","prompt":"x","cache_retention":"1h"}`); err == nil {
		t.Fatal("invalid spawn cache_retention accepted")
	}
	if state := set(roleChild.ID, "short"); state.Effective != "short" || state.Conversation != "short" {
		t.Fatalf("conversation must beat role: %+v", state)
	}
	if err = e.SetConversationModel(ctx, roleChild.ID, "", "kimi/k2", ""); err != nil || effective(roleChild.ID) != "short" {
		t.Fatalf("model switch must keep retention: %q %v", effective(roleChild.ID), err)
	}
	if state := set(roleChild.ID, ""); state.Effective != "long" || state.Conversation != "" {
		t.Fatalf("cleared override falls back to role: %+v", state)
	}
	if state := set(parent, "long"); state.Effective != "long" {
		t.Fatalf("parent override %+v", state)
	}
	raw, err := e.capability(ctx, parent, "runtime.info", json.RawMessage(`{}`))
	var info RuntimeInfo
	if err != nil || json.Unmarshal(raw, &info) != nil || info.CacheRetention != "long" {
		t.Fatalf("runtime.info %s %v", raw, err)
	}

	for _, args := range []string{`{"retention":"1h"}`, `{"ttl":"long"}`} {
		if _, err = e.capability(ctx, parent, "cache.retention", json.RawMessage(args)); err == nil {
			t.Fatalf("%s accepted", args)
		}
	}
	raw, _ = json.Marshal(map[string]any{"entry": harness.Entry{ID: "bad", Kind: harness.Subagent, Title: "Bad", Content: "x", CacheRetention: "1h"}})
	if _, err = e.harnessCapability(ctx, parent, "harness.create", raw); err == nil {
		t.Fatal("invalid role cacheRetention accepted")
	}
}
