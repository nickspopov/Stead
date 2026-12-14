package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVoiceKeyCommands(t *testing.T) {
	keys := map[string]string{}
	previous := [3]any{voiceConfigured, voiceSetKey, voiceRemoveKey}
	voiceConfigured = func(_ context.Context, root string) (bool, error) { _, ok := keys[root]; return ok, nil }
	voiceSetKey = func(_ context.Context, root, key string) error { keys[root] = key; return nil }
	voiceRemoveKey = func(_ context.Context, root string) error { delete(keys, root); return nil }
	t.Cleanup(func() {
		voiceConfigured = previous[0].(func(context.Context, string) (bool, error))
		voiceSetKey = previous[1].(func(context.Context, string, string) error)
		voiceRemoveKey = previous[2].(func(context.Context, string) error)
	})
	root, standalone := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{}`), 0600)
	os.MkdirAll(filepath.Join(root, "agents", "kira"), 0700)
	const key = "sk-test-0123456789abcdef"
	run := func(stdin string, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if err := runVoice(args, strings.NewReader(stdin), &out, &stderr); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if strings.Contains(out.String()+stderr.String(), key) {
			t.Fatalf("%v printed the key", args)
		}
		return out.String()
	}
	run(key+"\n", "set-key", "--home", filepath.Join(root, "agents", "kira"))
	run(key+"2", "set-key", "--home", standalone)
	if len(keys) != 2 || keys[root] != key || keys[standalone] != key+"2" {
		t.Fatalf("stored under %v", keys)
	}
	if out := run("", "status", "--root", root); !strings.Contains(out, "OpenAI voice key: configured") {
		t.Fatal(out)
	}
	run("", "remove-key", "--root", root)
	if out := run("", "status", "--root", root); !strings.Contains(out, "not configured") || len(keys) != 1 {
		t.Fatal(out)
	}
	for _, args := range [][]string{{"set-key", "--root", root}, {"status", "--root", root, "--home", standalone}, {"show", "--root", root}, {"set-key", key}} {
		if err := runVoice(args, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}
