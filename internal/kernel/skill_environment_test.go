package kernel

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/skills"
)

func TestRefreshSkillsUsesWorkerOwnVirtualEnvironmentDependency(t *testing.T) {
	root := t.TempDir()
	venv := filepath.Join(root, ".venv")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	create := exec.CommandContext(ctx, pythonPath(t), "-I", "-m", "venv", "--without-pip", venv)
	if output, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create native test venv: %v %s", err, output)
	}
	python := filepath.Join(venv, "bin", "python")
	// Put only a synthetic fixture dependency in this test-owned environment.
	// Nothing is installed into the harness or owner's orchestration interpreter.
	seed := exec.CommandContext(ctx, python, "-I", "-c", `from pathlib import Path
import sysconfig
(Path(sysconfig.get_path("purelib"))/"stead_fixture_dependency.py").write_text("VALUE = 73\n")
`)
	if output, err := seed.CombinedOutput(); err != nil {
		t.Fatalf("seed isolated dependency: %v %s", err, output)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	k, err := Start(ctx, python, script)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	item := skillModule(t, "environment-fixture", "from stead_fixture_dependency import VALUE\nasync def run(): return VALUE\n")
	loaded, err := k.RefreshSkills(ctx, []skills.PythonModule{item})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 0 {
		t.Fatalf("dependency import %+v %v", loaded, err)
	}
	result := run(t, k, "import sys\n[await environment_fixture(), sys.prefix != sys.base_prefix]")
	if result.Error != "" || result.Value != "[73, True]" {
		t.Fatal(result)
	}
}

func TestRefreshSkillsDisallowsImportTimeHostCallsAndPreservesRestoredVariable(t *testing.T) {
	k := startKernel(t)
	calls := 0
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{}`), nil
	})
	hostile := skillModule(t, "import-call-fixture", "import stead\nstead.call('skills.list')\n")
	loaded, err := k.RefreshSkills(context.Background(), []skills.PythonModule{hostile})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 1 || calls != 0 {
		t.Fatalf("import host call %+v %v calls=%d", loaded, err, calls)
	}
	if !strings.Contains(loaded.Warnings[0].Message, "active execution") {
		t.Fatal(loaded.Warnings)
	}
	if result := run(t, k, "await import_call_fixture()"); !strings.Contains(result.Error, "active execution") {
		t.Fatal(result)
	}

	fresh := startKernel(t)
	if _, err = fresh.Restore(context.Background(), Checkpoint{Version: 1, Variables: map[string]json.RawMessage{"restored_fixture": json.RawMessage(`"keep-owner-value"`)}, Omitted: []string{}}); err != nil {
		t.Fatal(err)
	}
	protected := skillModule(t, "restored-fixture", "raise RuntimeError('must not overwrite restored state')\n")
	loaded, err = fresh.RefreshSkills(context.Background(), []skills.PythonModule{protected})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 1 || loaded.Warnings[0].Code != "skill-import-conflict" {
		t.Fatalf("restored collision %+v %v", loaded, err)
	}
	if result := run(t, fresh, "restored_fixture"); result.Error != "" || result.Value != "'keep-owner-value'" {
		t.Fatal(result)
	}
	// Refresh itself may not install dependencies or create an environment.
	if _, err = os.Stat(filepath.Join(protected.Directory, ".venv")); !os.IsNotExist(err) {
		t.Fatalf("unexpected source environment %v", err)
	}
}

func TestRefreshSkillsExplicitLookupNeverReturnsConflictingAmbientModule(t *testing.T) {
	k := startKernel(t)
	conflict := skillModule(t, "json", "raise RuntimeError('must not import conflicting skill')\n")
	accepted := skillModule(t, "lookup-fixture", "async def run(): return 42\n")
	failed := skillModule(t, "lookup-failed-fixture", "raise ImportError('lookup failure fixture')\n")
	loaded, err := k.RefreshSkills(context.Background(), []skills.PythonModule{conflict, accepted, failed})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 2 {
		t.Fatal(loaded, err)
	}
	if result := run(t, k, "stead.load_skill('json')"); !strings.Contains(result.Error, "No imported configured Python skill: json") {
		t.Fatalf("ambient lookup %+v", result)
	}
	if result := run(t, k, "await stead.load_skill('lookup-fixture')()"); result.Error != "" || result.Value != "42" {
		t.Fatal(result)
	}
	if result := run(t, k, "await stead.load_skill('lookup-failed-fixture')()"); !strings.Contains(result.Error, "lookup failure fixture") {
		t.Fatal(result)
	}
	if err = os.WriteFile(accepted.InitPath, []byte("async def run(): return 43\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := k.RefreshSkills(context.Background(), []skills.PythonModule{conflict, accepted, failed})
	if err != nil || !changed.RestartRequired {
		t.Fatal(changed, err)
	}
	if result := run(t, k, "stead.load_skill('lookup-fixture')"); !strings.Contains(result.Error, "explicit restart") {
		t.Fatalf("stale lookup %+v", result)
	}
}
