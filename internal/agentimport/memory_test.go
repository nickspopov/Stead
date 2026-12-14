package agentimport

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const testAgent = "agent-1"

func writeTree(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, "memfs", testAgent, "memory", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func memoryDir(root *os.Root) string {
	return filepath.Join(root.Name(), "memfs", testAgent, "memory")
}

func TestReadMemorySystemLayout(t *testing.T) {
	root := writeTree(t, map[string]string{
		"system/persona.md":           "I am the agent.",
		"system/project/notes.md":     "See [[top]], [[reference/api.md#auth|API]], [[reference]], [[gone]] and [[skills/tool/SKILL.md]].",
		"top.md":                      "Back to [[system/project/notes]].",
		"reference/api.md":            "SECRET-CONTENT",
		"reference/diagram.png":       "SECRET-CONTENT",
		"reference/bad.md":            "\xff",
		".git/config":                 "SECRET-CONTENT",
		".gitignore":                  "x",
		"skills/tool/SKILL.md":        "---\nname: tool\n---\n",
		"skills/tool/scripts/run.sh":  "echo SECRET-CONTENT",
		"skills/tool/assets/logo.bin": "\x00\x01",
		"skills/tool/.cache":          "x",
		"skills/draft/notes.md":       "x",
		"skills/README.md":            "x",
	})
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("SECRET-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(memoryDir(root), "system", "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../reference/api.md", filepath.Join(memoryDir(root), "skills", "tool", "api.md")); err != nil {
		t.Fatal(err)
	}

	got, err := ReadMemory(context.Background(), root, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	wantFiles := map[string]string{
		"persona.md":       "I am the agent.",
		"project_notes.md": "See [[notes/top]], [[reference/api.md#auth|API]], [[reference]], [[gone]] and [[skills/tool/SKILL.md]].",
		"notes/top.md":     "Back to [[project_notes]].",
		"reference/api.md": "SECRET-CONTENT",
	}
	if !reflect.DeepEqual(got.Files, wantFiles) {
		t.Fatalf("files = %#v", got.Files)
	}
	wantSkills := map[string][]byte{
		"tool/SKILL.md":        []byte("---\nname: tool\n---\n"),
		"tool/scripts/run.sh":  []byte("echo SECRET-CONTENT"),
		"tool/assets/logo.bin": []byte("\x00\x01"),
	}
	if !reflect.DeepEqual(got.Skills, wantSkills) {
		t.Fatalf("skills = %#v", got.Skills)
	}
	wantWarnings := []string{
		`memory: ".gitignore": hidden entry not imported`,
		`memory: "reference/bad.md": not imported: not UTF-8 text within the memory file limit`,
		`memory: "reference/diagram.png": non-Markdown file not imported`,
		`skills: "README.md": not a skill directory`,
		`skills: "draft": no regular SKILL.md; skill not imported`,
		`skills: "tool/.cache": hidden entry not imported`,
		`skills: "tool/api.md": symlink not imported`,
		`memory: "system/link.md": symlink not imported`,
		`memory: "system/project/notes.md": 1 links do not resolve to imported memory`,
		`memory: "system/project/notes.md": 1 links point to skills, which are no longer in memory`,
	}
	if !slices.Equal(got.Warnings, wantWarnings) {
		t.Fatalf("warnings = %#v", got.Warnings)
	}
}

func TestReadMemoryRootIndexLayout(t *testing.T) {
	files := map[string]string{
		"MEMORY.md":        "Index: [[projects/app]]",
		"style.md":         "Short answers.",
		"projects/app.md":  "Details.",
		"system/legacy.md": "Deferred here.",
	}
	got, err := ReadMemory(context.Background(), writeTree(t, files), testAgent)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Files, files) || len(got.Skills) != 0 || len(got.Warnings) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestReadMemoryRejects(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"core collision": {"system/a_b.md": "x", "system/a/b.md": "y"},
		"core not text":  {"system/persona.md": "\x00"},
	} {
		if _, err := ReadMemory(context.Background(), writeTree(t, files), testAgent); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	root := writeTree(t, map[string]string{"system/persona.md": "x"})
	for _, id := range []string{"", "..", "../agent-1", ".hidden", "other"} {
		if _, err := ReadMemory(context.Background(), root, id); err == nil {
			t.Errorf("agent ID %q: no error", id)
		}
	}
}

func TestReadMemoryDeferredCollisionWarns(t *testing.T) {
	got, err := ReadMemory(context.Background(), writeTree(t, map[string]string{"notes/a.md": "x", "a.md": "y", "system/p.md": "z"}), testAgent)
	if err != nil {
		t.Fatal(err)
	}
	if got.Files["notes/a.md"] != "y" || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], `"notes/a.md": not imported`) {
		t.Fatalf("got %#v", got)
	}
}
