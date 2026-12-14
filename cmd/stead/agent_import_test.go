package main

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/profiles"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

func TestAgentImport(t *testing.T) {
	root := agentRoot(t)
	src := t.TempDir()
	ctx := context.Background()
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	conv := "conversations/" + enc("default:agent-test") + "/"
	files := map[string]string{
		"agents/" + enc("agent-test") + ".json":                `{"id":"agent-test","name":"Harbor","system":"Old system instruction","description":"Lab","model":"unused"}`,
		"memfs/agent-test/memory/system/persona.md":            "# Harbor\nI keep the lighthouse.",
		"memfs/agent-test/memory/places/sea.md":                "# Sea\nSalt water.",
		"memfs/agent-test/memory/skills/boats/SKILL.md":        "---\nname: boats\ndescription: Check boats\n---\nList boats.",
		"memfs/agent-test/memory/skills/boats/scripts/list.py": "raise RuntimeError()",
		conv + "conversation.json":                             `{"id":"default","agent_id":"agent-test"}`,
		conv + "manifest.json":                                 `{"schema_version":2,"message_format":"pi-session-entry-jsonl","provider_stack":"pi-ai"}`,
		conv + "messages.jsonl": `{"type":"message","id":"e1","parentId":null,"message":{"role":"user","id":"m1","timestamp":1786000000000,"content":"Choose a sail color"}}
{"type":"message","id":"e2","parentId":"e1","message":{"role":"assistant","id":"m2","timestamp":1786000000100,"content":[{"type":"thinking","thinking":"not archived"},{"type":"toolCall","name":"MessageChannel","id":"call","arguments":{"action":"send","channel":"chat","chat_id":"room","message":"Use turquoise"}}]}}
{"type":"message","id":"e3","parentId":"e2","message":{"role":"toolResult","toolCallId":"call","id":"m3","timestamp":1786000000200,"isError":false,"content":[{"type":"text","text":"not archived"}]}}`,
	}
	for name, text := range files {
		file := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"import", "--source", src, "--source-id", "agent-test", "--id", "harbor"}
	home := profiles.Home(root, "harbor")
	for _, name := range []string{"a", "b", "c", "d"} {
		file := filepath.Join(src, "memfs/agent-test/memory/system", name+".md")
		if err := os.WriteFile(file, []byte(strings.Repeat("x", memory.MaxFileChars)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := agentCommand(args, io.Discard); err == nil || !strings.Contains(err.Error(), "64000") {
		t.Fatalf("preview should catch oversized memory: %v", err)
	}
	for _, name := range []string{"a", "b", "c", "d"} {
		if err := os.Remove(filepath.Join(src, "memfs/agent-test/memory/system", name+".md")); err != nil {
			t.Fatal(err)
		}
	}
	if s := runAgent(t, args...); !strings.Contains(s, "Preview only") || !strings.Contains(s, "1 archived conversations") || strings.Contains(s, "Old system instruction") {
		t.Fatal(s)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatal("preview published profile")
	}
	args = append(args, "--apply")
	runAgent(t, args...)
	if err := agentCommand(args, io.Discard); err == nil {
		t.Fatal("overwrote profile")
	}
	if status, err := service.ReadStatus(home); err != nil || status.Intent != "stopped" {
		t.Fatal(status, err)
	}
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := mem.Snapshot(ctx)
	if err != nil || !strings.Contains(snapshot.Text, "lighthouse") || strings.Contains(snapshot.Text, "likes tea") || strings.Contains(snapshot.Text, "Old system instruction") {
		t.Fatal(snapshot.Text, err)
	}
	if got, err := mem.Read(ctx, "places/sea.md"); err != nil || !strings.Contains(got, "Salt water") {
		t.Fatal(got, err)
	}
	for _, path := range []string{"migration-report.md", "source-review.json", "imported-skills/boats/scripts/list.py", "skills/after-migration-cleanup/references/local-code.md"} {
		if _, err := os.Stat(filepath.Join(home, path)); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := skills.New(skills.Config{AgentHome: home})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := manager.Discover()
	if err != nil || len(cat.Warnings) != 0 || len(cat.Skills) != 1 || cat.Skills[0].Name != "after-migration-cleanup" {
		t.Fatal(cat, err)
	}
	db, err := store.OpenReadOnly(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for term, want := range map[string]int{"turquoise": 1, "sail color": 1, "not archived": 0} {
		hits, err := db.RecallSearch(ctx, term, "", "", 10)
		if err != nil || len(hits) != want {
			t.Fatal(term, hits, err)
		}
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(src, name))
		if err != nil || string(got) != want {
			t.Fatal("source changed", name, err)
		}
	}
}
