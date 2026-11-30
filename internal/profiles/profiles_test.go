package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/service"
)

func seedDefault(t *testing.T, root string) {
	t.Helper()
	home := Home(root, DefaultID)
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	config := `{"provider":"anthropic","model":"m1","thinking":"high","ownerUserId":"U1","workspaceId":"T1","slack":{"botTokenRef":"keychain:x"},"python":"/p"}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "human.md", "# Human\n\nLikes tea.\n", "facts"); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "projects.md", "# Projects\n", "projects"); err != nil {
		t.Fatal(err)
	}
}

func config(t *testing.T, root, id string) map[string]any {
	t.Helper()
	c, err := readConfig(Home(root, id))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, root, id, path string) (string, error) {
	t.Helper()
	mem, err := memory.Open(filepath.Join(Home(root, id), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	return mem.Read(context.Background(), path)
}

func TestCreateSeedsBlankPersonaAndHuman(t *testing.T) {
	root := t.TempDir()
	seedDefault(t, root)
	ctx := context.Background()
	id, err := Create(ctx, root, CreateOptions{Name: "Kira Research", Role: "research assistant"})
	if err != nil || id != "kira-research" {
		t.Fatalf("Create = %q, %v", id, err)
	}
	c := config(t, root, id)
	got, _ := json.Marshal(c)
	want := `{"mode":"harness","model":"m1","name":"Kira Research","ownerUserId":"U1","provider":"anthropic","taskWorkers":4,"thinking":"high","workspaceId":"T1"}`
	if string(got) != want {
		t.Fatalf("config = %s, want %s", got, want)
	}
	if persona, _ := read(t, root, id, "persona.md"); persona != "# Persona\n\nI am Kira Research, the owner's agent. Role: research assistant.\n" {
		t.Fatalf("persona = %q", persona)
	}
	if human, _ := read(t, root, id, "human.md"); human != "# Human\n\nLikes tea.\n" {
		t.Fatalf("human = %q", human)
	}
	if _, err := read(t, root, id, "projects.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("projects.md copied: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "agents"))
	if len(entries) != 2 {
		t.Fatalf("staging left behind: %v", entries)
	}

	id, err = Create(ctx, root, CreateOptions{ID: "solo", Name: "Solo", Model: "openai/m2", Copy: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if c := config(t, root, id); c["provider"] != "openai" || c["model"] != "m2" || c["thinking"] != nil {
		t.Fatalf("model override config = %v", c)
	}
	if human, _ := read(t, root, id, "human.md"); strings.Contains(human, "tea") {
		t.Fatalf("human.md copied despite empty copy: %q", human)
	}
	if id, err = Create(ctx, root, CreateOptions{ID: "proj", Name: "P", From: "kira-research", Copy: []string{"persona.md"}}); err != nil {
		t.Fatal(err)
	}
	if persona, _ := read(t, root, id, "persona.md"); !strings.Contains(persona, "Kira Research") {
		t.Fatalf("persona not copied from kira: %q", persona)
	}

	for _, bad := range []CreateOptions{
		{Name: ""}, {Name: "x", ID: "Bad_ID"}, {Name: "!!!"}, {Name: "x", Model: "nomodel"},
		{Name: "x", From: "ghost"}, {Name: "x", From: "../agents/default"}, {Name: "x", From: "./default"}, {Name: "x", Copy: []string{"../config.json"}}, {Name: "x", Copy: []string{"missing.md"}},
		{Name: "x", Role: "two\nlines"},
	} {
		if _, err := Create(ctx, root, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Create(%+v) = %v, want ErrInvalid", bad, err)
		}
	}
	if _, err := Create(ctx, root, CreateOptions{Name: "Solo"}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate = %v", err)
	}
	// A symlinked profile directory is not a profile: it could point outside the root.
	if err := os.Symlink(Home(root, DefaultID), Home(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, root, CreateOptions{Name: "x", From: "link"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create from symlinked profile = %v", err)
	}
}

func TestRenameAndArchive(t *testing.T) {
	root := t.TempDir()
	seedDefault(t, root)
	ctx := context.Background()
	if _, err := Create(ctx, root, CreateOptions{ID: "kira", Name: "Kira"}); err != nil {
		t.Fatal(err)
	}
	if err := Rename(root, "kira", "  Kira Two "); err != nil {
		t.Fatal(err)
	}
	if c := config(t, root, "kira"); c["name"] != "Kira Two" || c["taskWorkers"] != float64(4) {
		t.Fatalf("renamed config = %v", c)
	}
	if err := Rename(root, "ghost", "X"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename ghost = %v", err)
	}
	if _, err := Archive(root, DefaultID, time.Now()); !errors.Is(err, ErrDefault) {
		t.Fatalf("archive default = %v", err)
	}
	// The host cannot start without its defaultAgent.
	if err := os.WriteFile(filepath.Join(root, "host.json"), []byte(`{"defaultAgent":"kira"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Archive(root, "kira", time.Now()); !errors.Is(err, ErrDefault) {
		t.Fatalf("archive defaultAgent = %v", err)
	}
	os.Remove(filepath.Join(root, "host.json"))
	owner, err := service.Acquire(Home(root, "kira"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Archive(root, "kira", time.Now()); !errors.Is(err, ErrRunning) {
		t.Fatalf("archive running = %v", err)
	}
	owner.Close()
	name, err := Archive(root, "kira", time.Date(2026, 11, 29, 22, 46, 0, 0, time.FixedZone("CET", 3600)))
	if err != nil || name != "kira-20261129T214600Z" {
		t.Fatalf("archive = %q, %v", name, err)
	}
	if _, err := os.Stat(filepath.Join(root, "archive", name, "memory", ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Home(root, "kira")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kira still under agents: %v", err)
	}
	if _, err := Archive(root, "kira", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("archive twice = %v", err)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Kira": "kira", " Kira  Research! ": "kira-research", "Ünïcode 2": "n-code-2", "!!": "", strings.Repeat("ab", 40): strings.Repeat("ab", 16)} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
