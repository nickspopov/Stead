package store

import (
	"context"
	"testing"
)

func TestCLISessionPerProviderOutlivesConversation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	agy := CLISession{Conversation: id, Provider: "agy", SessionID: "s1", SeenCount: 2, SeenHash: "h"}
	claude := CLISession{Conversation: id, Provider: "claude-cli", SessionID: "s2", Dir: "/home/c", SeenCount: 1}
	replaced := claude
	replaced.SessionID, replaced.SeenCount, replaced.Fingerprint = "s3", 4, "f"
	for _, r := range []CLISession{agy, claude, replaced} {
		if err = s.PutCLISession(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []CLISession{agy, replaced} {
		if got, ok, err := s.CLISession(ctx, id, want.Provider); err != nil || !ok || got != want {
			t.Fatalf("record = %+v %v %v, want %+v", got, ok, err, want)
		}
	}
	if err = s.PurgeConversation(ctx, id); err != nil {
		t.Fatal(err)
	}
	// A record names files outside the store: it stays until the provider removed them.
	if orphans, err := s.OrphanCLISessions(ctx); err != nil || len(orphans) != 2 {
		t.Fatalf("orphans = %+v %v", orphans, err)
	}
	for _, provider := range []string{"agy", "claude-cli"} {
		if err = s.DeleteCLISession(ctx, id, provider); err != nil {
			t.Fatal(err)
		}
	}
	if orphans, err := s.OrphanCLISessions(ctx); err != nil || len(orphans) != 0 {
		t.Fatalf("orphans after delete = %+v %v", orphans, err)
	}
	if exists, err := s.ConversationExists(ctx, id); err != nil || exists {
		t.Fatalf("exists = %v %v", exists, err)
	}
}
