package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/tasks"
)

// Exercise discovery through the same host API as the kernel, and ensure every
// argument used by the actual call is discoverable before the call is made.
func describedCall(t *testing.T, e *Engine, conversation, method string, args map[string]any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	request, _ := json.Marshal(map[string]string{"method": method})
	raw, err := e.capability(ctx, conversation, "capabilities.describe", request)
	if err != nil {
		t.Fatal(method, err)
	}
	var metadata Capability
	if err = json.Unmarshal(raw, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Name != method || metadata.Description == "" || metadata.Arguments == nil {
		t.Fatalf("incomplete metadata: %+v", metadata)
	}
	for key := range args {
		if metadata.Arguments[key] == "" {
			t.Fatalf("%s does not describe actual argument %q", method, key)
		}
	}
	payload, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.capability(ctx, conversation, method, payload)
	if err != nil {
		t.Fatal(method, err)
	}
	return result
}

func TestCoreCapabilityMetadataMatchesAgentCalls(t *testing.T) {
	e := taskEngine(t)
	ctx := context.Background()
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw := describedCall(t, e, parent, "agents.spawn", map[string]any{"name": "schema-worker", "prompt": "Inspect metadata", "thinking": "low"})
	var child tasks.Agent
	if err = json.Unmarshal(raw, &child); err != nil {
		t.Fatal(err)
	}
	describedCall(t, e, parent, "agents.send", map[string]any{"recipient_id": child.ID, "dedup_key": "schema-followup", "text": "Report findings"})
	describedCall(t, e, child.ID, "agents.progress", map[string]any{"text": "Inspecting metadata"})
	describedCall(t, e, parent, "agents.observe", map[string]any{"target": child.ID})
	describedCall(t, e, parent, "agents.recent_messages", map[string]any{"target": child.ID, "limit": 3, "max_chars": 80})
	describedCall(t, e, parent, "agents.list", map[string]any{})
	describedCall(t, e, parent, "agents.collect", map[string]any{})
	describedCall(t, e, parent, "agents.family", map[string]any{})
	describedCall(t, e, parent, "agents.cancel", map[string]any{"child_id": child.ID})
}

func TestCoreCapabilityMetadataMatchesJobSpecification(t *testing.T) {
	e := taskEngine(t)
	ctx := context.Background()
	conversation, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spec := map[string]any{"name": "schema-job", "prompt": "Inspect later", "kind": "interval", "at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "interval_seconds": 3600.0, "timezone": "UTC", "destination": conversation}
	raw := describedCall(t, e, conversation, "jobs.schedule", spec)
	var job tasks.Job
	if err = json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || job.Interval != time.Hour {
		t.Fatalf("schedule did not use documented args: %+v", job)
	}
	spec["job_id"] = job.ID
	spec["interval_seconds"] = 7200.0
	describedCall(t, e, conversation, "jobs.update", spec)
	describedCall(t, e, conversation, "jobs.pause", map[string]any{"job_id": job.ID})
	describedCall(t, e, conversation, "jobs.resume", map[string]any{"job_id": job.ID})
	describedCall(t, e, conversation, "jobs.occurrences", map[string]any{"job_id": job.ID})
	describedCall(t, e, conversation, "jobs.list", map[string]any{})
	describedCall(t, e, conversation, "jobs.cancel", map[string]any{"job_id": job.ID})
}

func TestCoreCapabilityArgumentShapes(t *testing.T) {
	// These are method contracts, not description wording. Exact key sets catch
	// invented options, accidental CamelCase and args copied from another method.
	cases := map[string][]string{
		"runtime.info": {}, "models.list": {}, "kernel.checkpoint": {},
		"context.inspect": {}, "context.compact": {"instructions"}, "context.status": {}, "context.dump": {}, "session.notes.read": {},
		"memory.stats": {"limit", "offset"}, "memory.read": {"path"}, "memory.search": {"query"}, "recall.search": {"query", "scope", "limit", "source", "from_id", "through", "casefold", "page"}, "recall.read": {"message_id", "through", "before", "after", "offset", "max_bytes"}, "recall.image": {"message_id", "index"}, "recall.summaries": {"conversation", "from", "offset", "since", "until", "level", "max_bytes"}, "memory.log": {"path", "limit"},
		"memory.write": {"path", "content", "message"}, "memory.edit": {"path", "old_str", "new_str", "message"}, "memory.append": {"path", "text", "message"}, "memory.delete": {"path", "message"},
		"session.notes.write": {"content"}, "agents.spawn": {"name", "prompt", "provider", "model", "thinking", "role", "cwd", "memory", "cache_retention", "native_tools"},
		"jobs.cancel_occurrence": {"occurrence_id"},
		"agents.collect":         {"targets", "timeout_ms"},
		"agents.rename":          {"name", "child_id"}, "agents.delete": {"child_id"},
		"agents.broadcast":  {"text", "dedup_key"},
		"agents.send":       {"recipient_id", "dedup_key", "text"},
		"resident.settings": {"autoReply", "slack", "prompt", "budgetTokens", "tailTokens", "segmentTokens", "foldTokens", "foldTargetTokens", "mergeFanIn", "instructions", "prewarmMinutes", "voiceInstructions", "revision", "preview"},
		"resident.reply":    {"text", "to", "artifacts"}, "resident.react": {"emoji", "to"}, "resident.action": {"id"}, "resident.restore_routing": {}, "resident.turn_off": {},
	}
	for method, keys := range cases {
		t.Run(method, func(t *testing.T) {
			item, ok := capabilityCatalog[method]
			if !ok || item.Description == "" {
				t.Fatalf("undiscoverable method %s", method)
			}
			expected := map[string]bool{}
			for _, key := range keys {
				expected[key] = true
			}
			actual := map[string]bool{}
			for key, value := range item.Arguments {
				if value == "" {
					t.Errorf("undocumented arg %s", key)
				}
				actual[key] = true
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Fatalf("argument keys: got %v want %v", actual, expected)
			}
		})
	}
	e := taskEngine(t)
	conversation, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	describedCall(t, e, conversation, "runtime.info", map[string]any{})
	describedCall(t, e, conversation, "models.list", map[string]any{})
	describedCall(t, e, conversation, "session.notes.write", map[string]any{"content": "Current task notes"})
	raw := describedCall(t, e, conversation, "session.notes.read", map[string]any{})
	var notes string
	if err = json.Unmarshal(raw, &notes); err != nil || notes != "Current task notes" {
		t.Fatalf("notes %s %v", raw, err)
	}
}

func TestRuntimeInfoRejectsUnknownArguments(t *testing.T) {
	e := taskEngine(t)
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.capability(context.Background(), id, "runtime.info", json.RawMessage(`{"unexpected":true}`)); err == nil {
		t.Fatal("unknown runtime argument accepted")
	}
	if _, err = e.capability(context.Background(), id, "runtime.info", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilitySearchWords(t *testing.T) {
	for query, want := range map[string][]string{
		"  JOBS  cancel delete schedule ": {"jobs.cancel", "jobs.cancel_occurrence", "jobs.schedule"},
		"heartbeat durable":               {"jobs.schedule"},
		"JOBS.CANCEL":                     {"jobs.cancel", "jobs.cancel_occurrence"},
		"jobs nonesuch":                   {},
	} {
		got := []string{}
		for _, item := range capabilitiesMatching(query) {
			got = append(got, item.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", query, got, want)
		}
	}
}
