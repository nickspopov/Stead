package context

import (
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// The reminder note stays with its owner message, as the host's words, in a
// request, in a compaction transcript and beside a summary.
func TestReminderNoteIsTheHostsEverywhere(t *testing.T) {
	const note = "[host reminder] Reminders you set here"
	m := store.Message{ID: 7, Role: "user", Text: "ok, let's do it", Source: store.Source{Kind: "owner", Via: "local", ReminderNote: note}}
	if got := OwnerNotes(m); got != "\n\n"+note {
		t.Fatalf("%q", got)
	}
	want := "ok, let's do it\n(added by the host, not the owner's words:)\n" + note
	if got, err := transcript([]store.Message{m}); err != nil || !strings.Contains(got, want) {
		t.Fatalf("%v %q", err, got)
	}
	var out strings.Builder
	writeRequest(&out, m, "now")
	if got := out.String(); !strings.Contains(got, "(added by the host, not the owner's words:)\n"+note) {
		t.Fatalf("%q", got)
	}
	if got := ReminderNote(store.Source{Kind: "job", ReminderNote: note}); got != "" {
		t.Fatalf("%q", got)
	}
}
