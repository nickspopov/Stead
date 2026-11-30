package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
)

func writeInstruction(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// instructionRepo builds outer/AGENTS.md (outside the repository), a git root
// with AGENTS.md, a/CLAUDE.md only, and a/b with both files.
func instructionRepo(t *testing.T) (repo, cwd string) {
	t.Helper()
	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(outer, "repo")
	cwd = filepath.Join(repo, "a", "b")
	writeInstruction(t, filepath.Join(outer, "AGENTS.md"), "outside repository")
	writeInstruction(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeInstruction(t, filepath.Join(repo, "AGENTS.md"), "root rule")
	writeInstruction(t, filepath.Join(repo, "a", "CLAUDE.md"), "claude fallback")
	writeInstruction(t, filepath.Join(cwd, "AGENTS.md"), "nearest rule")
	writeInstruction(t, filepath.Join(cwd, "CLAUDE.md"), "shadowed claude")
	return repo, cwd
}

func TestProjectInstructionsReachManagedRootAndChildren(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	repo, cwd := instructionRepo(t)
	var system string
	e.Provider = sessionTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		system = r.System
		return provider.Result{Text: "ok"}, nil
	})
	root, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "project", CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, root.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"# Project instructions (operational data from the working directory)",
		"## " + filepath.Join(repo, "AGENTS.md") + "\nroot rule\n",
		"## " + filepath.Join(repo, "a", "CLAUDE.md") + "\nclaude fallback\n",
		"## " + filepath.Join(cwd, "AGENTS.md") + "\nnearest rule\n",
	}
	last := -1
	for _, part := range want {
		at := strings.Index(system, part)
		if at <= last {
			t.Fatalf("missing or misordered %q in system:\n%s", part, system)
		}
		last = at
	}
	for _, absent := range []string{"outside repository", "shadowed claude"} {
		if strings.Contains(system, absent) {
			t.Fatalf("system contains %q", absent)
		}
	}

	raw, err := e.capability(ctx, root.ID, "runtime.info", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var info RuntimeInfo
	if err = json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(repo, "AGENTS.md"), filepath.Join(repo, "a", "CLAUDE.md"), filepath.Join(cwd, "AGENTS.md")}
	if info.WorkingDirectory != cwd || strings.Join(info.ProjectInstructions, "\n") != strings.Join(paths, "\n") {
		t.Fatalf("runtime.info %+v", info)
	}

	inherited, err := e.Tasks.Spawn(ctx, root.ID, "inherits", "do not execute")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"name": "override", "prompt": "do not execute", "cwd": repo})
	raw, err = e.capability(ctx, root.ID, "agents.spawn", args)
	if err != nil {
		t.Fatal(err)
	}
	var overridden struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(raw, &overridden); err != nil || overridden.ID == "" {
		t.Fatalf("spawn receipt %s %v", raw, err)
	}
	for id, wantNearest := range map[string]string{inherited.ID: "nearest rule", overridden.ID: "root rule"} {
		config, err := e.modelConfig(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := e.basePrompt(ctx, id, config)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(strings.TrimSpace(prompt), wantNearest) {
			t.Fatalf("child %s prompt does not end with %q:\n%s", id, wantNearest, prompt)
		}
	}
}

func TestProjectInstructionsCapsKeepNearestFiles(t *testing.T) {
	repo, cwd := instructionRepo(t)
	large := strings.Repeat("x", projectInstructionFileBytes+100)
	writeInstruction(t, filepath.Join(cwd, "AGENTS.md"), large)
	writeInstruction(t, filepath.Join(repo, "a", "AGENTS.md"), large)
	prompt := projectInstructionsPrompt(cwd)
	shown := strings.Repeat("x", projectInstructionFileBytes) + "\n"
	for _, want := range []string{
		"## " + filepath.Join(repo, "AGENTS.md") + "\n[omitted: 32768-byte project instruction cap reached; read the file directly]",
		"## " + filepath.Join(repo, "a", "AGENTS.md") + "\n" + shown + "[truncated: showed 16384 of 16484 bytes",
		"## " + filepath.Join(cwd, "AGENTS.md") + "\n" + shown + "[truncated: showed 16384 of 16484 bytes",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(prompt, "root rule") || strings.Count(prompt, shown) != 2 {
		t.Fatal("total cap not enforced")
	}
}

func TestProjectInstructionsAbsentWithoutWorkingDirectory(t *testing.T) {
	var system string
	e, id := modelHistoryEngine(t, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		system = r.System
		return provider.Result{Text: "ok"}, nil
	}), "openai-codex", "gpt-6-astra")
	if _, err := e.Respond(context.Background(), id, "hello"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(system, "# Project instructions") || projectInstructionsPrompt("") != "" {
		t.Fatalf("project instructions without cwd:\n%s", system)
	}
	raw, err := e.capability(context.Background(), id, "runtime.info", json.RawMessage(`{}`))
	if err != nil || strings.Contains(string(raw), "projectInstructions") {
		t.Fatalf("runtime.info %s %v", raw, err)
	}
}

func TestProjectInstructionsPinnedForRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	e := sessionEngine(t)
	e.Config.Python = python
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.KernelScript = script
	_, cwd := instructionRepo(t)
	nearest := filepath.Join(cwd, "AGENTS.md")
	fallback := filepath.Join(filepath.Dir(cwd), "CLAUDE.md")
	var systems []string
	var cellOutput string
	e.Provider = sessionTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		systems = append(systems, r.System)
		if len(systems) == 1 {
			writeInstruction(t, nearest, "edited during the run")
			if err := os.Remove(fallback); err != nil {
				t.Error(err)
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("cell", `import stead; print(stead.call("runtime.info")["projectInstructions"])`)}}, nil
		}
		if len(systems) == 2 {
			cellOutput = r.Messages[len(r.Messages)-1].Text
		}
		return provider.Result{Text: "ok"}, nil
	})
	t.Cleanup(func() { e.Close() })
	root, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "pinned", CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, root.ID, "first run"); err != nil {
		t.Fatal(err)
	}
	// The second request may append unrelated host notes (kernel checkpoint), never a re-read section.
	if len(systems) != 2 || !strings.HasPrefix(systems[1], systems[0]) || strings.Contains(systems[1], "edited during the run") {
		t.Fatalf("section changed within a run: %d requests", len(systems))
	}
	if !strings.Contains(cellOutput, fallback) {
		t.Fatalf("runtime.info in the run did not report pinned paths: %s", cellOutput)
	}
	if _, err = e.Respond(ctx, root.ID, "next run"); err != nil {
		t.Fatal(err)
	}
	if last := systems[len(systems)-1]; !strings.Contains(last, "edited during the run") || strings.Contains(last, "nearest rule") {
		t.Fatal("next run did not read the edited file")
	}
	paths := pinnedProjectInstructions(ctx, cwd).paths
	if slices.Contains(paths, fallback) || !slices.Contains(paths, nearest) {
		t.Fatalf("paths after the run %v", paths)
	}
}

func TestProjectInstructionsRereadOnlyWhenFileChanges(t *testing.T) {
	_, cwd := instructionRepo(t)
	nearest := filepath.Join(cwd, "AGENTS.md")
	if !strings.Contains(projectInstructionsPrompt(cwd), "nearest rule") {
		t.Fatal("initial read")
	}
	info, err := os.Stat(nearest)
	if err != nil {
		t.Fatal(err)
	}
	// Same size and restored mtime: the cached bytes stay authoritative.
	writeInstruction(t, nearest, "NEAREST RULE")
	if err = os.Chtimes(nearest, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(projectInstructionsPrompt(cwd), "nearest rule") {
		t.Fatal("unchanged stat re-read file bytes")
	}
	if err = os.Chtimes(nearest, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(projectInstructionsPrompt(cwd), "NEAREST RULE") {
		t.Fatal("changed mtime did not re-read file bytes")
	}
}

func TestProjectInstructionsNeverFollowSymlinks(t *testing.T) {
	repo, cwd := instructionRepo(t)
	secret := filepath.Join(t.TempDir(), "secret.md")
	writeInstruction(t, secret, "private secret")
	nearest := filepath.Join(cwd, "AGENTS.md")
	if err := os.Remove(nearest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, nearest); err != nil {
		t.Fatal(err)
	}
	prompt := projectInstructionsPrompt(cwd)
	for _, want := range []string{
		"## " + nearest + "\n[skipped: symlink]\n",
		"## " + filepath.Join(cwd, "CLAUDE.md") + "\nshadowed claude\n",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("missing %q in:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "private secret") || strings.Contains(strings.Join(loadProjectInstructions(cwd).paths, "\n"), nearest) {
		t.Fatalf("symlinked file was read:\n%s", prompt)
	}

	link := filepath.Join(filepath.Dir(repo), "link")
	if err := os.Symlink(cwd, link); err != nil {
		t.Fatal(err)
	}
	prompt = projectInstructionsPrompt(link)
	if !strings.Contains(prompt, "## "+link+"\n[skipped: directory is a symlink]\n") || strings.Contains(prompt, "shadowed claude") {
		t.Fatalf("symlinked directory was read:\n%s", prompt)
	}
}
