package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	if !strings.Contains(base.Text, "- notes/\n  - topic.md — Topic notes\n") || !strings.Contains(current.Text, "- notes/\n  - topic.md — Topic notes\n") {
		t.Fatalf("the deferred listing must stay unchanged:\n%s", current.Text)
	}

	want := "AGREEMENT.md new external AGREEMENT.md|human.md deleted external human removal|persona.md changed external persona.md|notes/topic.md changed external notes/topic.md|"
	changes, err := m.ChangesAt(ctx, base.Revision, current.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if got := listed(changes); got != want || changes.From != base.Revision || changes.To != current.Revision || changes.Missing {
		t.Fatalf("changes %+v, want\n%s\ngot\n%s", changes, want, got)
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
	if err != nil || listed(again) != listed(changes) {
		t.Fatalf("retry after restart %+v %v, want %+v", again, err, changes)
	}
	same, err := m.ChangesAt(ctx, current.Revision, current.Revision)
	if err != nil || len(same.Files) != 0 {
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
	if !changes.Missing || len(changes.Files) != 0 {
		t.Fatalf("changes %+v", changes)
	}
}

func listed(c Changes) string {
	var out strings.Builder
	for _, f := range c.Files {
		fmt.Fprintf(&out, "%s %s %s%s|", f.Path, f.Status, f.Writers[0].Conversation, f.Subject)
	}
	return out.String()
}

// The newest commit touching a path names its writer; DiffAt shows only hunks.
func TestChangesAtNamesTheNewestWriterAndDiffAtShowsHunks(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	base := mustSnapshot(t, m)
	if err := m.Write(ctx, "persona.md", "# Persona\n\nFIRST\n", "first\n\n"+ConversationTrailer+": conv-a"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "persona.md", "# Persona\n\nSECOND\n", "second\n\n"+ConversationTrailer+": conv-b"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "notes/x.md", "x\n", "manual"); err != nil {
		t.Fatal(err)
	}
	current := mustSnapshot(t, m)
	changes, err := m.ChangesAt(ctx, base.Revision, current.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if got := listed(changes); got != "persona.md changed conv-bsecond|notes/x.md new manual|" {
		t.Fatalf("changes %s", got)
	}
	if !slices.Equal(changes.Files[0].Writers, []Writer{{Conversation: "conv-b"}, {Conversation: "conv-a"}}) || len(changes.Files[1].Writers) != 1 {
		t.Fatalf("writers %+v", changes.Files)
	}
	if age := time.Since(time.Unix(0, changes.Files[0].CommittedNS)); age < 0 || age > time.Minute {
		t.Fatalf("committed %v ago", age)
	}
	diff, err := m.DiffAt(ctx, base.Revision, current.Revision, "persona.md")
	if err != nil || !strings.HasPrefix(diff, "@@") || !strings.Contains(diff, "+SECOND\n") || strings.Contains(diff, "diff --git") {
		t.Fatalf("diff %q %v", diff, err)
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
	if changes, err := m.ChangesAt(ctx, base.Revision, current.Revision); err == nil || len(changes.Files) != 0 {
		t.Fatalf("a Git failure must be an error, got %+v %v", changes, err)
	}
}
