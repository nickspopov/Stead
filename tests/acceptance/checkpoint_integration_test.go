package acceptance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nickspopov/stead/internal/kernel"
)

func TestRealKernelDataCheckpointDiskRestartNoReplay(t *testing.T) {
	ctx := context.Background()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		python, _ = exec.LookPath("python3.13")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	script := filepath.Join(repo, "python/stead_repl.py")
	marker := filepath.Join(root, "effect.txt")
	first, err := kernel.Start(ctx, python, script)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	code := fmt.Sprintf("from pathlib import Path\nPath(%q).write_text('one effect')\ndata = {'answer': 42, 'items': [None, True, 1.5]}\ndef omitted_function():\n    return 'not durable'\ndata['answer']", marker)
	result, err := first.Execute(ctx, code)
	if err != nil || result.Error != "" || result.Value != "42" {
		t.Fatalf("execution: %+v %v", result, err)
	}
	checkpoint, err := first.Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(checkpoint.Omitted, "omitted_function") {
		t.Fatalf("function omission not visible: %+v", checkpoint.Omitted)
	}
	encoded, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "checkpoint.json")
	if err = os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var restored kernel.Checkpoint
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	second, err := kernel.Start(ctx, python, script)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err = second.Restore(ctx, restored); err != nil {
		t.Fatal(err)
	}
	result, err = second.Execute(ctx, "(data['answer'], data['items'], 'omitted_function' in globals())")
	if err != nil || result.Error != "" || result.Value != "(42, [None, True, 1.5], False)" {
		t.Fatalf("restored data: %+v %v", result, err)
	}
	content, err := os.ReadFile(marker)
	if err != nil || string(content) != "one effect" {
		t.Fatalf("unexpected effect replay: %q %v", content, err)
	}
	if _, err = second.Restore(ctx, restored); err == nil {
		t.Fatal("restore overwrote already-used namespace")
	}
	result, err = second.Execute(ctx, "data['answer']")
	if err != nil || result.Value != "42" {
		t.Fatalf("rejected restore damaged namespace: %+v %v", result, err)
	}
}
