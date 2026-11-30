package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestStateReplaceAndReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	if value, err := s.GetState(ctx, "missing"); value != nil || err != nil {
		t.Fatalf("missing state: %v", err)
	}
	for _, test := range []struct {
		key   string
		value json.RawMessage
	}{{"", json.RawMessage(`1`)}, {"bad", nil}, {"bad", json.RawMessage(`{"broken"`)}} {
		if err := s.PutState(ctx, test.key, test.value); err == nil {
			t.Fatal("invalid state accepted")
		}
	}
	if err := s.PutState(ctx, "checkpoint", json.RawMessage(`{"old":true}`)); err != nil {
		t.Fatal(err)
	}
	want := json.RawMessage(` {"new": [1,2], "unicode":"Γειά"} `)
	if err := s.PutState(ctx, "checkpoint", want); err != nil {
		t.Fatal(err)
	}
	if err := s.PutState(ctx, "null", json.RawMessage(`null`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.GetState(ctx, "checkpoint")
	if err != nil || string(got) != string(want) {
		t.Fatalf("state = %s, %v", got, err)
	}
	got, err = reopened.GetState(ctx, "null")
	if err != nil || string(got) != "null" {
		t.Fatalf("null = %s, %v", got, err)
	}
	execTestSQL(t, reopened, "PRAGMA query_only=ON")
	if err := reopened.PutState(ctx, "checkpoint", json.RawMessage(`false`)); err == nil {
		t.Fatal("read-only state write succeeded")
	}
	got, err = reopened.GetState(ctx, "checkpoint")
	if err != nil || string(got) != string(want) {
		t.Fatalf("failed write changed state = %s, %v", got, err)
	}
}

func TestSearchAndConversationListStableEvidence(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	ids, err := s.ListConversations(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("empty list = %v, %v", ids, err)
	}
	first, second, empty := conversation(t, s), conversation(t, s), conversation(t, s)
	messages := []struct {
		conversation string
		message      Message
	}{
		{first, Message{ID: 999, Role: "user", Text: "needle and 100%"}},
		{second, Message{Role: "assistant", Text: "needle in another conversation", ProviderData: json.RawMessage(`{"native":"opaque"}`)}},
		{first, Message{Role: "tool", Text: "latest needle", ToolCallID: "call1"}},
		{second, Message{Role: "user", Text: "uppercase OTHER"}},
	}
	for _, item := range messages {
		if err := s.Append(ctx, item.conversation, item.message); err != nil {
			t.Fatal(err)
		}
	}
	before := history(t, s, first)
	if before[0].ID <= 0 || before[0].ID == 999 || before[1].ID <= before[0].ID {
		t.Fatalf("unstable/externally assigned IDs: %#v", before)
	}
	hits, err := s.Search(ctx, "needle", 2)
	if err != nil || len(hits) != 2 {
		t.Fatalf("search = %#v, %v", hits, err)
	}
	if hits[0].ConversationID != first || hits[0].Message.ID != before[1].ID || hits[1].ConversationID != second || string(hits[1].Message.ProviderData) != `{"native":"opaque"}` {
		t.Fatalf("search order/content = %#v", hits)
	}
	literal, err := s.Search(ctx, "%", 10)
	if err != nil || len(literal) != 1 || literal[0].Message.ID != before[0].ID {
		t.Fatalf("literal percent = %#v, %v", literal, err)
	}
	caseHits, err := s.Search(ctx, "NEEDLE", 10)
	if err != nil || len(caseHits) != 3 {
		t.Fatalf("LIKE case matching = %#v, %v", caseHits, err)
	}
	none, err := s.Search(ctx, "absent", 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("absent = %#v, %v", none, err)
	}
	for _, test := range []struct {
		query string
		limit int
	}{{"", 10}, {"needle", 0}, {"needle", 101}} {
		if _, err := s.Search(ctx, test.query, test.limit); err == nil {
			t.Fatal("invalid search accepted")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := history(t, reopened, first); !reflect.DeepEqual(got, before) {
		t.Fatalf("reopen changed evidence IDs: %#v", got)
	}
	ids, err = reopened.ListConversations(ctx)
	if err != nil || !reflect.DeepEqual(ids, []string{first, second, empty}) {
		t.Fatalf("list = %v, %v", ids, err)
	}
	after, err := reopened.Search(ctx, "needle", 2)
	if err != nil || !reflect.DeepEqual(after, hits) {
		t.Fatalf("reopen changed hits: %#v, %v", after, err)
	}
}

func TestStateAndRecallContextErrors(t *testing.T) {
	s, _ := openTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.PutState(ctx, "key", json.RawMessage(`1`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("put canceled: %v", err)
	}
	if _, err := s.GetState(ctx, "key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("get canceled: %v", err)
	}
	if _, err := s.ListConversations(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("list canceled: %v", err)
	}
	if _, err := s.Search(ctx, "query", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("search canceled: %v", err)
	}
}
