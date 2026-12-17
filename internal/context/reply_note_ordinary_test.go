package context

import (
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// A reply to a long message of an ordinary chat names the recall call that
// returns it whole; a short one and a Resident final keep their exact bytes.
func TestReplyNoteNamesRecallForLongOrdinaryMessages(t *testing.T) {
	owner := store.Source{Kind: "owner", Via: "local", ReplyTo: "m:12"}
	short := store.Message{Role: "user", Text: "why?", Source: owner, Reply: &store.ReplyTarget{MessageID: 12, Text: "It is\nsettled.", Ordinary: true}}
	if got := ReplyNote(short); got != "\n\n[host reply-to] The owner is replying to your earlier message [m12]: \"It is settled.\"" {
		t.Fatalf("short note %q", got)
	}
	exact := strings.Repeat("é", 300)
	if got := ReplyNote(store.Message{Role: "user", Text: "x", Source: owner, Reply: &store.ReplyTarget{MessageID: 12, Text: exact, Ordinary: true}}); strings.Contains(got, "recall") {
		t.Fatalf("uncut note names recall: %q", got)
	}
	long := strings.Repeat("é", 301)
	want := "\n\n[host reply-to] The owner is replying to your earlier message [m12]: \"" + exact + "…\"; full text: stead.recall.read(12)"
	if got := ReplyNote(store.Message{Role: "user", Text: "x", Source: owner, Reply: &store.ReplyTarget{MessageID: 12, Text: long, Ordinary: true}}); got != want {
		t.Fatalf("long note %q\nwant %q", got, want)
	}
	final := store.Message{Role: "user", Text: "x", Source: store.Source{Kind: "owner", Via: "local", ReplyTo: "f:7"}, Reply: &store.ReplyTarget{MessageID: 7, Text: long}}
	if got := ReplyNote(final); strings.Contains(got, "recall") || !strings.HasSuffix(got, "…\"") {
		t.Fatalf("Resident final note changed: %q", got)
	}
}
