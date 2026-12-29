package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
)

// catalogKey mirrors sessions.CatalogKey; store tests cannot import sessions.
const catalogKey = "sessions/v1/catalog"

func TestConversationCatalogCreationIsAtomic(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	catalog := json.RawMessage(`{"sessions":["provided-id"]}`)
	if err := s.CreateConversationWithState(ctx, "provided-id", catalogKey, catalog, false, nil); err != nil {
		t.Fatal(err)
	}
	ids, err := s.ListConversations(ctx)
	if err != nil || !reflect.DeepEqual(ids, []string{"provided-id"}) {
		t.Fatalf("IDs %v %v", ids, err)
	}
	raw, err := s.GetState(ctx, catalogKey)
	if err != nil || string(raw) != string(catalog) {
		t.Fatalf("catalog %s %v", raw, err)
	}
	if err = s.CreateConversationWithState(ctx, "provided-id", catalogKey, json.RawMessage(`"wrong"`), false, nil); err == nil {
		t.Fatal("duplicate create accepted")
	}
	raw, _ = s.GetState(ctx, catalogKey)
	if string(raw) != string(catalog) {
		t.Fatal("failed duplicate changed catalog")
	}
	execTestSQL(t, s, `CREATE TRIGGER reject_catalog BEFORE UPDATE ON state WHEN NEW.key='sessions/v1/catalog' BEGIN SELECT RAISE(ABORT,'fixture catalog rejected'); END;`)
	if err = s.CreateConversationWithState(ctx, "rolled-back", catalogKey, json.RawMessage(`"rejected"`), false, nil); err == nil {
		t.Fatal("trigger failure not reported")
	}
	ids, _ = s.ListConversations(ctx)
	if !reflect.DeepEqual(ids, []string{"provided-id"}) {
		t.Fatalf("partial create: %v", ids)
	}
	for _, args := range []struct {
		id, key string
		value   json.RawMessage
	}{
		{"", "key", json.RawMessage(`{}`)}, {"id", "", json.RawMessage(`{}`)}, {"id", "key", json.RawMessage(`bad`)},
	} {
		if err = s.CreateConversationWithState(ctx, args.id, args.key, args.value, false, nil); err == nil {
			t.Fatal("invalid create accepted")
		}
	}
}

func TestConversationPurgeDeletesOnlyOwnedOperationalData(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	target := conversation(t, s)
	other := conversation(t, s)
	run, err := s.StartRunWithInput(ctx, target, "erase private history", nil, "target-input")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendRunInput(ctx, run, "target-steering", "erase steering too", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "target result"}); err != nil {
		t.Fatal(err)
	}
	otherRun, err := s.StartRunWithInput(ctx, other, "keep other history", nil, "other-input")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, otherRun, "completed", &Message{Role: "assistant", Text: "other result"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range conversationStateKeys(target) {
		if err = s.PutState(ctx, key, json.RawMessage(`"erase"`)); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Contains(conversationStateKeys(target), "context:media:"+target) {
		t.Fatal("purge leaves the media choice behind")
	}
	if !slices.Contains(conversationStateKeys(target), "reflection:cursor:"+target) {
		t.Fatal("reflection cursor is not conversation state")
	}
	if !slices.Contains(conversationStateKeys(target), "reflection:child:"+target) {
		t.Fatal("reflector child marker is not conversation state")
	}
	keep := append(conversationStateKeys(other), "harness/v1/global", "global-facts", "model/"+target+"-different", "unrelated/"+target, "reflection:settings", "reflection:run")
	for _, key := range keep {
		if err = s.PutState(ctx, key, json.RawMessage(`"keep"`)); err != nil {
			t.Fatal(err)
		}
	}
	ownedOperation := "continual/v1/operation/target-task-hash"
	ownedReceipt, _ := json.Marshal(map[string]string{"session_id": target, "status": "completed", "result": "private result"})
	if err = s.PutState(ctx, ownedOperation, ownedReceipt); err != nil {
		t.Fatal(err)
	}
	otherReceipt, _ := json.Marshal(map[string]string{"session_id": other, "status": "completed"})
	for key, receipt := range map[string]json.RawMessage{
		"continual/v1/operation/other-task-hash":  otherReceipt,
		"continual/v1/operation/legacy-ownerless": json.RawMessage(`{"status":"completed"}`),
	} {
		if err = s.PutState(ctx, key, receipt); err != nil {
			t.Fatal(err)
		}
	}
	tombstone := json.RawMessage(`{"sessions":[{"status":"deleted"}]}`)
	if err = s.DeleteConversationWithState(ctx, target, catalogKey, tombstone); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Messages(ctx, target); !errors.Is(err, ErrNotFound) {
		t.Fatalf("target still exists: %v", err)
	}
	for _, key := range conversationStateKeys(target) {
		raw, err := s.GetState(ctx, key)
		if err != nil || raw != nil {
			t.Errorf("state remains %s: %s %v", key, raw, err)
		}
	}
	ownedRaw, err := s.GetState(ctx, ownedOperation)
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err = json.Unmarshal(ownedRaw, &receipt); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(receipt, map[string]string{"session_id": target, "status": "deleted"}) {
		t.Fatalf("operation retained private result or lost replay fence: %s", ownedRaw)
	}
	for _, key := range keep {
		raw, err := s.GetState(ctx, key)
		if err != nil || string(raw) != `"keep"` {
			t.Errorf("unrelated state changed %s: %s %v", key, raw, err)
		}
	}
	for _, key := range []string{"continual/v1/operation/other-task-hash", "continual/v1/operation/legacy-ownerless"} {
		raw, err := s.GetState(ctx, key)
		if err != nil || raw == nil {
			t.Errorf("unowned operation deleted: %s %v", key, err)
		}
	}
	for _, key := range []string{"target-input", "target-steering"} {
		status, _, err := s.InputReceipt(ctx, key)
		if err != nil || status != "unknown" {
			t.Errorf("receipt remains %s: %s %v", key, status, err)
		}
	}
	result, ok, err := s.CompletedResponse(ctx, "other-input")
	if err != nil || !ok || result != "other result" {
		t.Fatalf("other receipt: %s %v %v", result, ok, err)
	}
	raw, _ := s.GetState(ctx, catalogKey)
	if string(raw) != string(tombstone) {
		t.Fatalf("missing tombstone: %s", raw)
	}
}

func TestConversationPurgeRejectsActiveRunsAndRollsBackFailure(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRunWithInput(ctx, id, "private history", nil, "purge-input")
	if err != nil {
		t.Fatal(err)
	}
	before := json.RawMessage(`"deleting"`)
	if err = s.PutState(ctx, catalogKey, before); err != nil {
		t.Fatal(err)
	}
	if err = s.PutState(ctx, "kernel/"+id, json.RawMessage(`"saved"`)); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteConversationWithState(ctx, id, catalogKey, json.RawMessage(`"deleted"`)); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("active deletion: %v", err)
	}
	if err = s.FinishRun(ctx, run, "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, `CREATE TRIGGER fail_purge BEFORE UPDATE ON state WHEN NEW.key='sessions/v1/catalog' BEGIN SELECT RAISE(ABORT,'fixture purge rejected'); END;`)
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			failures <- s.DeleteConversationWithState(ctx, id, catalogKey, json.RawMessage(`"deleted"`))
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err == nil {
			t.Fatal("injected purge failure succeeded")
		}
	}
	if got := history(t, s, id); len(got) != 1 || got[0].Text != "private history" {
		t.Fatalf("partial purge: %+v", got)
	}
	if status := runStatus(t, s, run); status != "cancelled" {
		t.Fatalf("run lost: %s", status)
	}
	if status, _, err := s.InputReceipt(ctx, "purge-input"); err != nil || status != "cancelled" {
		t.Fatalf("receipt lost %s %v", status, err)
	}
	for key, want := range map[string]string{catalogKey: string(before), "kernel/" + id: `"saved"`} {
		raw, err := s.GetState(ctx, key)
		if err != nil || string(raw) != want {
			t.Errorf("rollback state %s %s %v", key, raw, err)
		}
	}
	execTestSQL(t, s, "DROP TRIGGER fail_purge")
	if err = s.DeleteConversationWithState(ctx, id, catalogKey, json.RawMessage(`"deleted"`)); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneConversationPurgeHasNoCatalogWrites(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	target := conversation(t, s)
	other := conversation(t, s)
	catalog := json.RawMessage(`{"sessions":["keep catalog unchanged"]}`)
	if err := s.PutState(ctx, catalogKey, catalog); err != nil {
		t.Fatal(err)
	}
	for _, key := range conversationStateKeys(target) {
		if err := s.PutState(ctx, key, json.RawMessage(`"remove"`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutState(ctx, "harness/v1/global", json.RawMessage(`"global facts"`)); err != nil {
		t.Fatal(err)
	}
	operation := json.RawMessage(`{"session_id":"` + target + `","status":"completed","result":"private proposal"}`)
	if err := s.PutState(ctx, "continual/v1/operation/standalone", operation); err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRunWithInput(ctx, target, "private input", nil, "standalone-input")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeConversation(ctx, target); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("active purge: %v", err)
	}
	if err = s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "private result"}); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, `CREATE TRIGGER reject_standalone BEFORE DELETE ON conversations BEGIN SELECT RAISE(ABORT,'fixture rejected'); END;`)
	if err = s.PurgeConversation(ctx, target); err == nil {
		t.Fatal("injected purge succeeded")
	}
	if got := history(t, s, target); len(got) != 2 {
		t.Fatalf("failed purge changed history: %+v", got)
	}
	if result, ok, err := s.CompletedResponse(ctx, "standalone-input"); err != nil || !ok || result != "private result" {
		t.Fatalf("receipt lost after rollback: %q %v %v", result, ok, err)
	}
	execTestSQL(t, s, "DROP TRIGGER reject_standalone")
	if err = s.PurgeConversation(ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Messages(ctx, target); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purged conversation remains %v", err)
	}
	if _, err = s.Messages(ctx, other); err != nil {
		t.Fatal("other conversation removed", err)
	}
	for _, key := range conversationStateKeys(target) {
		raw, err := s.GetState(ctx, key)
		if err != nil || raw != nil {
			t.Errorf("owned state retained %s %s %v", key, raw, err)
		}
	}
	raw, err := s.GetState(ctx, catalogKey)
	if err != nil || string(raw) != string(catalog) {
		t.Fatalf("catalog changed %s %v", raw, err)
	}
	raw, err = s.GetState(ctx, "harness/v1/global")
	if err != nil || string(raw) != `"global facts"` {
		t.Fatalf("global state changed %s %v", raw, err)
	}
	raw, err = s.GetState(ctx, "continual/v1/operation/standalone")
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err = json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(receipt, map[string]string{"session_id": target, "status": "deleted"}) {
		t.Fatalf("operation not sanitized: %s", raw)
	}
	if err = s.PurgeConversation(ctx, target); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing purge: %v", err)
	}
	if err = s.PurgeConversation(ctx, ""); err == nil {
		t.Fatal("empty ID accepted")
	}
}
