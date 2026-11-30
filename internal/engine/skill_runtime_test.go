package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

func TestSkillSourceChangeDuringProviderSkipsCellWithoutResettingKernel(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e, id, _ := harnessTestEngine(t, nil)
	e.Config.Python = python
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.KernelScript = script
	skill, err := e.Skills.Scaffold("engine-runtime-fixture", "Native engine runtime fixture", true)
	if err != nil {
		t.Fatal(err)
	}
	source := "async def run(value): return value + 1\n"
	if err = os.WriteFile(skill.Python.InitPath, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "must-not-exist")
	calls := 0
	tool := func(id, code string) provider.Result {
		args, marshalErr := json.Marshal(map[string]string{"code": code})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: id, Name: "python_repl", Arguments: args}}}
	}
	e.Provider = harnessTestProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
		calls++
		switch calls {
		case 1:
			if !strings.Contains(request.System, "engine-runtime-fixture") {
				t.Fatal("configured skill missing from request snapshot prompt")
			}
			return tool("warm-skill", "owner_value = 40\nawait engine_runtime_fixture(owner_value)"), nil
		case 2:
			latest := request.Messages[len(request.Messages)-1]
			if latest.Role != "tool" || !strings.Contains(latest.Text, `"value":"41"`) {
				t.Fatalf("skill not preimported: %+v", latest)
			}
			// This is the trust boundary: code changes after the model has received its
			// request but before its returned cell is admitted to the persistent kernel.
			if err = os.WriteFile(skill.Python.InitPath, []byte(strings.Replace(source, "+ 1", "+ 2", 1)), 0600); err != nil {
				t.Fatal(err)
			}
			pathJSON, _ := json.Marshal(marker)
			return tool("stale-effects", "from pathlib import Path\nPath("+string(pathJSON)+").write_text('forbidden')\nowner_value = 999\nawait engine_runtime_fixture(owner_value)"), nil
		case 3:
			latest := request.Messages[len(request.Messages)-1]
			if latest.Role != "tool" || !strings.Contains(latest.Text, "NOT executed") || !strings.Contains(latest.Text, `"restart_required":true`) {
				t.Fatalf("missing pre-execution refusal: %+v", latest)
			}
			return provider.Result{Text: "Skill changed; cell was not run. Explicit restart required."}, nil
		default:
			t.Fatal("unexpected provider step")
			return provider.Result{}, nil
		}
	})
	answer, err := e.Respond(ctx, id, "Use the configured skill, then handle a source change")
	if err != nil || !strings.Contains(answer, "cell was not run") || calls != 3 {
		t.Fatalf("response %q %v calls=%d", answer, err, calls)
	}
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("blocked cell performed filesystem effect: %v", err)
	}
	session := e.sessions[id]
	if session == nil || session.kernel == nil {
		t.Fatal("blocked cell cleared persistent kernel")
	}
	// Direct kernel inspection is a test-only check, not model code admission.
	state, err := session.kernel.Execute(ctx, "[owner_value, await engine_runtime_fixture(owner_value), 'Path' in globals()]")
	if err != nil || state.Error != "" || state.Value != "[40, 41, False]" {
		t.Fatalf("kernel state changed/reset despite refusal: %+v %v", state, err)
	}
}
