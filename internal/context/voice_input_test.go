package context

import (
	"github.com/nickspopov/stead/internal/store"
	"testing"
)

func TestVoiceBudgetIncludesPrivateDialogueWithoutChangingHistory(t *testing.T) {
	row := store.Message{Role: "user", Text: "Did it work?", Source: store.Source{Kind: "owner", Via: "voice", VoiceContext: "Assistant: Testing."}}
	history := []store.Message{row}
	got, err := historyTokens(history, Config{})
	if err != nil {
		t.Fatal(err)
	}
	projected := store.Message{Role: "user", Text: row.Text + VoiceNote(row.Source)}
	want, err := historyTokens([]store.Message{projected}, Config{})
	if err != nil || got != want || history[0].Text != row.Text {
		t.Fatalf("voice budget = %d, want %d; stored text %q, err %v", got, want, history[0].Text, err)
	}
}
