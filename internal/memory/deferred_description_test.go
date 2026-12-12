package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func deferredSection(t *testing.T, m *Memory) string {
	t.Helper()
	_, deferred, _ := strings.Cut(mustSnapshot(t, m).Text, "## Deferred memory (open directories with memory.list, files with memory.read)\n")
	return deferred
}

func TestSnapshotWithoutDescriptionsIsUnchanged(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{
		"notes/heading.md":     "# A heading is not a description\n",
		"notes/other-key.md":   "---\nname: other\n---\nbody\n",
		"notes/empty.md":       "---\ndescription: \"\"\n---\n",
		"notes/b/deep/file.md": "deep\n",
		"notes/fold.md":        "---\ndescription: >\n  folded\n---\n",
		"notes/open.md":        "---\ndescription: incomplete\n",
	}
	for i := range 11 {
		files["log/"+string(rune('a'+i))+".md"] = "---\ndescription: collapsed\n---\n"
	}
	if _, err := m.CommitAt(ctx, mustSnapshot(t, m).Revision, files, nil, "fixture"); err != nil {
		t.Fatal(err)
	}
	want := "- log/ — 11 files\n- notes/empty.md\n- notes/fold.md\n- notes/heading.md\n- notes/open.md\n- notes/other-key.md\n- notes/b/deep/file.md\n"
	if got := deferredSection(t, m); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	for _, e := range m.cache.entries {
		if _, ok := m.cache.descriptions[e.oid]; ok && strings.HasPrefix(e.path, "log/") {
			t.Fatalf("collapsed group file was read: %s", e.path)
		}
	}
}

func TestSnapshotShowsDeferredDescriptions(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{
		"deferred/x/a.md":  "---\ndescription: Open when deploying\n---\nsteps\n",
		"deferred/x/q.md":  "---\ndescription: \"Open when quoting\"\n---\n",
		"deferred/x/l.md":  "---\ndescription: " + strings.Repeat("é", 200) + "\n---\n",
		"deferred/x/no.md": "# Heading only\n",
	}
	if _, err := m.CommitAt(ctx, mustSnapshot(t, m).Revision, files, nil, "fixture"); err != nil {
		t.Fatal(err)
	}
	// Invalid content bypasses memory validation, as an external commit can.
	commitExternal(t, m, "deferred/x/z.md", []byte("---\ndescription: has NUL \x00\n---\n"))
	commitExternal(t, m, "deferred/x/w.md", []byte("---\ndescription: too wide\n---\n"+strings.Repeat("x", MaxFileChars)))
	commitExternal(t, m, "deferred/x/huge.md", []byte("---\ndescription: huge\n---\n"+strings.Repeat("x", MaxBlobBytes)))
	want := "- deferred/x/a.md — Open when deploying\n" +
		"- deferred/x/huge.md\n" +
		"- deferred/x/l.md — " + strings.Repeat("é", maxDeferredDescriptionChars-3) + "...\n" +
		"- deferred/x/no.md\n" +
		"- deferred/x/q.md — Open when quoting\n" +
		"- deferred/x/w.md\n" +
		"- deferred/x/z.md\n"
	if got := deferredSection(t, m); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSnapshotDescriptionsReadOnlyNewBlobs(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	for _, name := range []string{"a", "b", "c"} {
		if err := m.Write(ctx, "notes/"+name+".md", "---\ndescription: about "+name+"\n---\n", "add "+name); err != nil {
			t.Fatal(err)
		}
	}
	mustSnapshot(t, m)
	requested := filepath.Join(t.TempDir(), "batch.log")
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \"$*\" in *\"cat-file --batch\"*) tee -a '" + requested + "' | '" + m.git + "' \"$@\"; exit $?;; esac\nexec '" + m.git + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.git = wrapper
	if err := m.Write(ctx, "notes/b.md", "---\ndescription: about b, revised\n---\n", "revise b"); err != nil {
		t.Fatal(err)
	}
	deferred := deferredSection(t, m)
	if deferredSection(t, m) != deferred || !strings.Contains(deferred, "- notes/a.md — about a\n- notes/b.md — about b, revised\n- notes/c.md — about c\n") {
		t.Fatalf("unexpected listing:\n%s", deferred)
	}
	data, err := os.ReadFile(requested)
	if err != nil {
		t.Fatal(err)
	}
	if oids := strings.Fields(string(data)); len(oids) != 1 {
		t.Fatalf("only the revised blob should be read once, got %v", oids)
	}
}
