package kernel

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/skills"
)

func skillModule(t *testing.T, name, source string) skills.PythonModule {
	t.Helper()
	root := t.TempDir()
	importName := strings.ReplaceAll(name, "-", "_")
	dir := filepath.Join(root, "src", importName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	initPath := filepath.Join(dir, "__init__.py")
	manifestPath := filepath.Join(root, "pyproject.toml")
	if err := os.WriteFile(initPath, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, []byte("[project]\nname = "+`"`+name+`"`+"\nversion = \"0.1.0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return skills.PythonModule{Name: name, ImportName: importName, Directory: root, SourceDir: filepath.Join(root, "src"), InitPath: initPath, ManifestPath: manifestPath}
}

func TestRefreshSkillsCallableImportCaptureAndUnchangedNamespace(t *testing.T) {
	k := startKernel(t)
	item := skillModule(t, "callable-fixture", `import os
os.write(1, b'import-raw\n')
async def run(value):
    """Return the fixture value."""
    return value + 1
`)
	loaded, err := k.RefreshSkills(context.Background(), []skills.PythonModule{item})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 0 || loaded.RestartRequired || loaded.Stdout != "import-raw\n" || len(loaded.Fingerprint) != 64 {
		t.Fatalf("%+v %v", loaded, err)
	}
	result := run(t, k, "answer = 40\nawait callable_fixture(answer)")
	if result.Error != "" || result.Value != "41" {
		t.Fatal(result)
	}
	same, err := k.RefreshSkills(context.Background(), []skills.PythonModule{item})
	if err != nil || same.Fingerprint != loaded.Fingerprint || same.RestartRequired || same.Stdout != "" {
		t.Fatal(same, err)
	}
	if result := run(t, k, "answer"); result.Value != "40" {
		t.Fatal(result)
	}
	source, err := os.ReadFile(item.InitPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(item.InitPath, []byte(strings.Replace(string(source), "+ 1", "+ 2", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := k.RefreshSkills(context.Background(), []skills.PythonModule{item})
	if err != nil || !changed.RestartRequired || changed.Fingerprint == loaded.Fingerprint {
		t.Fatal(changed, err)
	}
	result = run(t, k, "[answer, await callable_fixture(answer)]")
	if result.Error != "" || result.Value != "[40, 41]" {
		t.Fatal(result)
	}
	newKernel := startKernel(t)
	if _, err := newKernel.RefreshSkills(context.Background(), []skills.PythonModule{item}); err != nil {
		t.Fatal(err)
	}
	if result := run(t, newKernel, "await callable_fixture(40)"); result.Error != "" || result.Value != "42" {
		t.Fatal(result)
	}
}

func TestRefreshSkillsFailurePlaceholderAndProtectedName(t *testing.T) {
	k := startKernel(t)
	failed := skillModule(t, "broken-fixture", "raise ImportError('missing fixture dependency')\n")
	protected := skillModule(t, "bash", "raise RuntimeError('must not import protected module')\n")
	loaded, err := k.RefreshSkills(context.Background(), []skills.PythonModule{failed, protected})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 2 {
		t.Fatal(loaded, err)
	}
	if result := run(t, k, "await broken_fixture()"); !strings.Contains(result.Error, "missing fixture dependency") {
		t.Fatal(result)
	}
	if result := run(t, k, "callable(bash)"); result.Error != "" || result.Value != "True" {
		t.Fatal(result)
	}
}

func TestRefreshSkillsDoesNotConsumeFreshRestoreAndDetectsSubmoduleChange(t *testing.T) {
	k := startKernel(t)
	item := skillModule(t, "submodule-fixture", "from .helpers import value\nasync def run():\n    return value\n")
	helper := filepath.Join(filepath.Dir(item.InitPath), "helpers.py")
	if err := os.WriteFile(helper, []byte("value = 41\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := k.RefreshSkills(context.Background(), []skills.PythonModule{item})
	if err != nil || loaded.Error != "" || len(loaded.Warnings) != 0 {
		t.Fatal(loaded, err)
	}
	if _, err := k.Restore(context.Background(), Checkpoint{Version: 1, Variables: map[string]json.RawMessage{"restored": json.RawMessage("42")}, Omitted: []string{}}); err != nil {
		t.Fatal(err)
	}
	if result := run(t, k, "[restored, await submodule_fixture()]"); result.Error != "" || result.Value != "[42, 41]" {
		t.Fatal(result)
	}
	if err := os.WriteFile(helper, []byte("value = 42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := k.RefreshSkills(context.Background(), []skills.PythonModule{item})
	if err != nil || !changed.RestartRequired || changed.Fingerprint == loaded.Fingerprint {
		t.Fatal(changed, err)
	}
}
