package context

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestReplyNoteQuotesTheAgentNotTheOwner(t *testing.T) {
	owner := store.Source{Kind: "owner", Via: "local", ReplyTo: "f:7"}
	final := store.Message{Role: "user", Text: "why?", Source: owner, Reply: &store.ReplyTarget{MessageID: 7, Text: "It is\nsettled."}}
	if got := ReplyNote(final); got != "\n\n[host reply-to] The owner is replying to your earlier message [m7]: \"It is settled.\"" {
		t.Fatalf("final note %q", got)
	}
	long := strings.Repeat("é", 301)
	action := store.Message{Role: "user", Text: "and this?", Source: owner, Reply: &store.ReplyTarget{ActionID: "resident/r/c/1", Text: long}}
	want := "\n\n[host reply-to] The owner is replying to your earlier resident.reply message (action resident/r/c/1, not a message ID): \"" + long[:len(long)-len("é")] + "…\"; full text: resident.action(\"resident/r/c/1\")"
	if got := ReplyNote(action); got != want {
		t.Fatalf("action note %q", got)
	}
	for _, m := range []store.Message{{Role: "user", Text: "x", Source: owner}, {Role: "user", Text: "x", Source: store.Source{Kind: "channel"}, Reply: final.Reply}} {
		if note := ReplyNote(m); note != "" {
			t.Fatalf("note without an owner link %q", note)
		}
	}
	body, err := transcript([]store.Message{final})
	if err != nil {
		t.Fatal(err)
	}
	if body != "[m0 user owner local]\nwhy?\n(added by the host, not the owner's words:)\n[host reply-to] The owner is replying to your earlier message [m7]: \"It is settled.\"\n\n" {
		t.Fatalf("fold transcript %q", body)
	}
	with, err := historyTokens([]store.Message{final}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	without, err := historyTokens([]store.Message{{Role: "user", Text: final.Text, Source: owner}}, Config{})
	if err != nil || with <= without {
		t.Fatalf("estimate %d with the note, %d without (%v)", with, without, err)
	}
}

// A reply to a long explicit message reaches the fold prompt as a host note
// that names the action and how to read it whole, and stays with the
// request shown verbatim beside the folds.
func TestReplyNoteSurvivesFolds(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := db.StartResidentRunMessage(ctx, id, store.Message{Role: "user", Text: "report please", Source: store.Source{Kind: "owner", Via: "local"}}, "", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	text := "Report: " + strings.Repeat("all good. ", 40)
	action, _, err := db.RecordResidentAction(ctx, store.ResidentAction{ID: "resident/r/c/1", RunID: run, Kind: "message", Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.FinishRun(ctx, run, "completed", &store.Message{Role: "assistant", Text: ""}); err != nil {
		t.Fatal(err)
	}
	reply := store.Source{Kind: "owner", Via: "local", ReplyTo: "a:" + strconv.FormatInt(action.Seq, 10)}
	if err = db.Append(ctx, id, store.Message{Role: "user", Text: "what about the backups?", Source: reply}); err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		call := "c" + strconv.Itoa(i)
		if _, err = db.AppendBatch(ctx, id, []store.Message{{Role: "assistant", Text: "Step. " + strings.Repeat("n", 300)},
			{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"step()"}`},
			{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: "exit 0 " + strings.Repeat("r", 600)}}); err != nil {
			t.Fatal(err)
		}
	}
	note := "[host reply-to] The owner is replying to your earlier resident.reply message (action resident/r/c/1, not a message ID): " + strconv.Quote(store.Excerpt(text, 300)) + "; full text: resident.action(\"resident/r/c/1\")"
	folded := false
	m := residentManager(t, db, func(_ context.Context, prompt string) (string, error) {
		if strings.Contains(prompt, "what about the backups?") {
			if !strings.Contains(prompt, "what about the backups?\n(added by the host, not the owner's words:)\n"+note) {
				t.Fatalf("fold prompt without the host note:\n%s", prompt)
			}
			folded = true
		}
		return "I reported.", nil
	})
	settings := residentSettings()
	if _, err = m.Prepare(ctx, id, settings, 1, 100); err != nil {
		t.Fatal(err)
	}
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range built.History {
		if strings.Contains(msg.Text, "what about the backups?") && strings.TrimSpace(ReplyNote(msg)) == note {
			return
		}
	}
	t.Fatalf("reply lost its attribution (prepared=%v)", folded)
}
