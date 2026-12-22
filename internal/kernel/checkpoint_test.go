package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckpointSaveReopenRestoreDataOnly(t *testing.T) {
	first := startKernel(t)
	result := run(t, first, `import math
number = 42
data = {'names': ['Alice', 'Ζωή'], 'enabled': True, 'missing': None, 'fraction': 1.25}
cycle = []
cycle.append(cycle)
pair = (1, 2)
not_finite = float('nan')
def callback():
    raise AssertionError('must not execute checkpoint hooks')
class Custom(dict):
    def items(self):
        raise AssertionError('must not execute checkpoint hooks')
custom = Custom(a=1)
`)
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	checkpoint, err := first.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Version != 1 || string(checkpoint.Variables["number"]) != "42" {
		t.Fatalf("%+v", checkpoint)
	}
	for _, name := range []string{"cycle", "pair", "not_finite", "callback", "Custom", "custom", "stead"} {
		if !slices.Contains(checkpoint.Omitted, name) {
			t.Fatalf("%s not explicitly omitted: %+v", name, checkpoint)
		}
	}
	encoded, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "checkpoint.json")
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	encoded, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var reopened Checkpoint
	if err := json.Unmarshal(encoded, &reopened); err != nil {
		t.Fatal(err)
	}
	second := startKernel(t)
	if _, err := second.Restore(context.Background(), reopened); err != nil {
		t.Fatal(err)
	}
	result = run(t, second, `assert number == 42
assert data == {'names': ['Alice', 'Ζωή'], 'enabled': True, 'missing': None, 'fraction': 1.25}
assert math.floor(1.5) == 1
assert 'callback' not in globals()
assert 'cycle' not in globals()
assert callable(stead.call)
number + 1`)
	if result.Error != "" || result.Value != "43" {
		t.Fatalf("%+v", result)
	}
	if _, err := second.Restore(context.Background(), reopened); err == nil || !strings.Contains(err.Error(), "fresh kernel") {
		t.Fatalf("live restore accepted: %v", err)
	}
}

func TestCheckpointBoundsAndValidation(t *testing.T) {
	t.Run("oversized variables explicitly omitted", func(t *testing.T) {
		k := startKernel(t)
		result := run(t, k, fmt.Sprintf("large = 'x' * %d\nsmall = 7", MaxCheckpointBytes+1))
		if result.Error != "" {
			t.Fatal(result.Error)
		}
		checkpoint, err := k.Save(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(checkpoint.Omitted, "large") || string(checkpoint.Variables["small"]) != "7" {
			t.Fatalf("%+v", checkpoint)
		}
	})
	t.Run("data filling the bound leaves room for omitted names", func(t *testing.T) {
		k := startKernel(t)
		result := run(t, k, fmt.Sprintf("a = 'x' * %d\nfor i in range(200):\n    globals()[f'z{i}'] = lambda: 0", MaxCheckpointBytes-1024))
		if result.Error != "" {
			t.Fatal(result.Error)
		}
		checkpoint, err := k.Save(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(checkpoint.Omitted, "z199") {
			t.Fatalf("z199 not omitted: %v", checkpoint.Omitted)
		}
	})
	t.Run("non-string namespace keys are skipped", func(t *testing.T) {
		k := startKernel(t)
		if result := run(t, k, "globals()[1] = 2\nkept = 3"); result.Error != "" {
			t.Fatal(result.Error)
		}
		checkpoint, err := k.Save(context.Background())
		if err != nil || string(checkpoint.Variables["kept"]) != "3" {
			t.Fatalf("%+v %v", checkpoint, err)
		}
		if result := run(t, k, "globals()[1]"); result.Value != "2" {
			t.Fatalf("live key lost: %+v", result)
		}
	})
	t.Run("invalid restore is atomic", func(t *testing.T) {
		k := startKernel(t)
		checkpoint := Checkpoint{Version: 1, Variables: map[string]json.RawMessage{
			"leaked": json.RawMessage("42"), "__builtins__": json.RawMessage("1")}, Omitted: []string{}}
		if _, err := k.Restore(context.Background(), checkpoint); err == nil {
			t.Fatal("reserved variable accepted")
		}
		result := run(t, k, "'leaked' in globals()")
		if result.Value != "False" {
			t.Fatalf("partial restore: %+v", result)
		}
	})
	t.Run("unsupported version does not fence fresh kernel", func(t *testing.T) {
		k := startKernel(t)
		checkpoint := Checkpoint{Version: 99, Variables: map[string]json.RawMessage{}, Omitted: []string{}}
		if _, err := k.Restore(context.Background(), checkpoint); err == nil {
			t.Fatal("unknown version accepted")
		}
		checkpoint.Version = 1
		if _, err := k.Restore(context.Background(), checkpoint); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("oversized external checkpoint rejected before dispatch", func(t *testing.T) {
		k := startKernel(t)
		checkpoint := Checkpoint{Version: 1, Variables: map[string]json.RawMessage{"large": json.RawMessage(`"` + strings.Repeat("x", MaxCheckpointBytes) + `"`)}, Omitted: []string{}}
		if _, err := k.Restore(context.Background(), checkpoint); err == nil {
			t.Fatal("oversized checkpoint accepted")
		}
		if result := run(t, k, "42"); result.Value != "42" {
			t.Fatal(result)
		}
	})
}

func TestNearLimitCheckpointWithHTMLCharactersRestores(t *testing.T) {
	first := startKernel(t)
	if result := run(t, first, fmt.Sprintf("text = '<>&' * %d", (MaxCheckpointBytes-4096)/3)); result.Error != "" {
		t.Fatal(result.Error)
	}
	checkpoint, err := first.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stored, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) > MaxCheckpointBytes {
		t.Fatalf("stored checkpoint is %d bytes", len(stored))
	}
	var reopened Checkpoint
	if err := json.Unmarshal(stored, &reopened); err != nil {
		t.Fatal(err)
	}
	second := startKernel(t)
	if _, err := second.Restore(context.Background(), reopened); err != nil {
		t.Fatal(err)
	}
	if result := run(t, second, "len(text)"); result.Value != fmt.Sprint((MaxCheckpointBytes-4096)/3*3) {
		t.Fatal(result)
	}
}
