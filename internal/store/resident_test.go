package store

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/sessions"
)

func TestResidentIsCreatedOnceAndSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	ordinary := conversation(t, s)
	if _, err := s.ResidentID(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent resident: %v", err)
	}
	id, err := s.CreateResident(ctx)
	if err != nil || IsArchive(id) {
		t.Fatalf("create %q %v", id, err)
	}
	if _, err = s.CreateResident(ctx); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second create: %v", err)
	}
	if ids, _ := s.ListConversations(ctx); len(ids) != 2 {
		t.Fatalf("refused create left a conversation: %v", ids)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.ResidentID(ctx); err != nil || got != id {
		t.Fatalf("reopened resident %q %v", got, err)
	}
	for conversation, want := range map[string]bool{id: true, ordinary: false, "missing": false} {
		if got, err := reopened.IsResident(ctx, conversation); err != nil || got != want {
			t.Fatalf("IsResident(%s)=%v %v", conversation, got, err)
		}
	}
}

func TestResidentConcurrentCreatesAcrossHandlesLeaveOne(t *testing.T) {
	ctx := context.Background()
	first, path := openTestStore(t)
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var wg sync.WaitGroup
	created := make(chan string, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := first
			if i%2 == 1 {
				s = second
			}
			id, err := s.CreateResident(ctx)
			if err == nil {
				created <- id
			} else if !errors.Is(err, ErrInvalidState) {
				t.Errorf("create: %v", err)
			}
		}()
	}
	wg.Wait()
	close(created)
	var ids []string
	for id := range created {
		ids = append(ids, id)
	}
	conversations, err := first.ListConversations(ctx)
	if err != nil || len(ids) != 1 || len(conversations) != 1 || conversations[0] != ids[0] {
		t.Fatalf("created %v conversations %v %v", ids, conversations, err)
	}
}

func TestResidentConversationCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, id, Message{Role: "user", Text: "keep me"}); err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeConversation(ctx, id); err == nil {
		t.Fatal("purge deleted the resident")
	}
	if err = s.DeleteConversationWithState(ctx, id, sessions.CatalogKey, json.RawMessage(`"deleted"`)); err == nil {
		t.Fatal("delete removed the resident")
	}
	if raw, err := s.GetState(ctx, sessions.CatalogKey); raw != nil || err != nil {
		t.Fatalf("refused delete published a tombstone: %s %v", raw, err)
	}
	messages, err := s.Messages(ctx, id)
	if err != nil || len(messages) != 1 {
		t.Fatalf("resident history %v %v", messages, err)
	}
	if got, err := s.ResidentID(ctx); err != nil || got != id {
		t.Fatalf("resident %q %v", got, err)
	}
	if err = s.ImportArchive(ctx, archiveFixture()); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("archive import into a store with a resident: %v", err)
	}
}
