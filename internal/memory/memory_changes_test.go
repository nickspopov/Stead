package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangesAtListsNetPathsOfManyExternalEdits(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	if err := m.Write(ctx, "notes/topic.md", "---\ndescription: Topic notes\n---\nfirst body\n", "nested"); err != nil {
		t.Fatal(err)
	}
	base := mustSnapshot(t, m)
	git := func(args ...string) {
		t.Helper()
		if _, err := m.command(ctx, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	commitExternal(t, m, "persona.md", []byte("# Persona\n\nREPLACED-RULE\n"))
	commitExternal(t, m, "notes/topic.md", []byte("---\ndescription: Topic notes\n---\nsecond body\n"))
	commitExternal(t, m, "AGREEMENT.md", []byte("# Agreement\n\nNEW-TERMS\n"))
	commitExternal(t, m, "notes/scratch.md", []byte("temporary\n"))
	git("rm", "-q", "--", "notes/scratch.md")
	git("commit", "-q", "-m", "external scratch removal")
	git("rm", "-q", "--", "human.md")
	git("commit", "-q", "-m", "external human removal")
	style, err := m.Read(ctx, "working-style.md")
	if err != nil {
		t.Fatal(err)
	}
	commitExternal(t, m, "working-style.md", []byte(style+"\nTRANSIENT\n"))
	commitExternal(t, m, "working-style.md", []byte(style))
	current := mustSnapshot(t, m)
	if !strings.Contains(base.Text, "- notes/topic.md — Topic notes\n") || !strings.Contains(current.Text, "- notes/topic.md — Topic notes\n") {
		t.Fatalf("the deferred listing must stay unchanged:\n%s", current.Text)
	}

	want := "- AGREEMENT.md — new\n- human.md — deleted\n- notes/topic.md — changed\n- persona.md — changed\n"
	changes, err := m.ChangesAt(ctx, base.Revision, current.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if changes.Text != want || changes.From != base.Revision || changes.To != current.Revision {
		t.Fatalf("changes %+v, want text\n%s", changes, want)
	}
	for _, body := range []string{"REPLACED-RULE", "NEW-TERMS", "second body", "No personal facts"} {
		if strings.Contains(changes.Text, body) {
			t.Fatalf("changes carry file content %q", body)
		}
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = m.ChangesAt(cancelled, base.Revision, current.Revision); err == nil {
		t.Fatal("a cancelled comparison must fail")
	}
	reopened, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.ChangesAt(ctx, base.Revision, current.Revision)
	if err != nil || again != changes {
		t.Fatalf("retry after restart %+v %v, want %+v", again, err, changes)
	}
	same, err := m.ChangesAt(ctx, current.Revision, current.Revision)
	if err != nil || same.Text != "" {
		t.Fatalf("unchanged revision %+v %v", same, err)
	}
}

func TestChangesAtSaysWhenTheEarlierRevisionIsGone(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	parent := mustSnapshot(t, m)
	if err := m.Write(ctx, "persona.md", "# Persona\n\nREWRITTEN-AWAY\n", "later rewritten"); err != nil {
		t.Fatal(err)
	}
	gone := mustSnapshot(t, m)
	for _, args := range [][]string{{"update-ref", branch, parent.Revision}, {"reflog", "expire", "--expire=now", "--all"}, {"gc", "-q", "--prune=now"}} {
		if _, err := m.command(ctx, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := m.ChangesAt(ctx, gone.Revision, parent.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if changes.Text != "- Comparison unavailable: the earlier memory revision is no longer in the repository.\n" {
		t.Fatalf("changes %q", changes.Text)
	}
}

func TestChangesAtIsBounded(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	base := mustSnapshot(t, m)
	files := map[string]string{}
	for i := range 60 {
		files[fmt.Sprintf("imports/batch/%03d-%s.md", i, strings.Repeat("x", 150))] = "body\n"
	}
	revision, err := m.CommitAt(ctx, base.Revision, files, nil, "bulk import")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := m.ChangesAt(ctx, base.Revision, revision)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(changes.Text)) > maxDeferredChars+100 || !strings.HasSuffix(changes.Text, " more changed files\n") {
		t.Fatalf("unbounded changes: %d runes, tail %q", len([]rune(changes.Text)), changes.Text[len(changes.Text)-60:])
	}
}

func TestChangesAtFailsOnEverythingButAMissingCommit(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	base := mustSnapshot(t, m)
	if err := m.Write(ctx, "notes/topic.md", "body\n", "nested"); err != nil {
		t.Fatal(err)
	}
	current := mustSnapshot(t, m)
	blob, err := m.command(ctx, nil, nil, "rev-parse", current.Revision+":notes/topic.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{strings.TrimSpace(blob), "HEAD", strings.ToUpper(base.Revision)} {
		if changes, err := m.ChangesAt(ctx, from, current.Revision); err == nil {
			t.Fatalf("from %q gave %+v", from, changes)
		}
	}
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \"$*\" in *--batch-check*) echo 'fatal: synthetic failure' >&2; exit 128;; esac\nexec '" + m.git + "' \"$@\"\n"
	if err = os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.git = wrapper
	if changes, err := m.ChangesAt(ctx, base.Revision, current.Revision); err == nil || changes.Text != "" {
		t.Fatalf("a Git failure must be an error, got %+v %v", changes, err)
	}
}
