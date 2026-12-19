package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type diagnosticMemory struct{}

func (diagnosticMemory) Snapshot(context.Context) (memory.Snapshot, error) {
	return memory.Snapshot{Revision: "test-revision", Text: "root memory"}, nil
}

func TestCompactionStatusReadsAutomaticReceiptWithoutContext(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 9; i++ {
		if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("h", 1400)}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := db.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	manager, err := contextmanager.New(diagnosticMemory{}, db, func(context.Context, string) (string, error) {
		calls++
		return " ", nil
	}, contextmanager.Config{ContextTokens: 12000, ReservedOutputTokens: 200, SafetyTokens: 100, TailTokens: 2400, SummaryBytes: 300})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Build(ctx, id, "base")
	var compactErr *contextmanager.CompactionError
	if !errors.As(err, &compactErr) || calls != 1 {
		t.Fatalf("automatic failure: calls=%d error=%v", calls, err)
	}
	reader := &Engine{Store: db}
	status, err := reader.CompactionStatus(ctx, id)
	if err != nil || status.Status != "idle" || status.Pending || status.LastAttempt == nil {
		t.Fatalf("automatic receipt requires manual request/context: %#v %v", status, err)
	}
	if status.LastAttempt.Status != "failed" || status.LastAttempt.Kind != "empty" || status.LastAttempt.Attempts != 1 {
		t.Fatalf("incorrect receipt: %#v", status.LastAttempt)
	}
	if notice := compactionDiagnostic(status); !strings.Contains(notice, "lastAttempt") || strings.Contains(notice, "private summary") {
		t.Fatalf("missing or unsafe automatic diagnostic: %s", notice)
	}
	pending, _ := db.GetState(ctx, "context:pending:"+id)
	projection, _ := db.GetState(ctx, "context:projection:"+id)
	after, _ := db.Messages(ctx, id)
	if len(pending) != 0 || len(projection) != 0 || !reflect.DeepEqual(before, after) {
		t.Fatal("status/failure changed request, projection, or source history")
	}
	// A manual request has independent state; it must not copy the receipt.
	status.Pending, status.Status = true, "pending"
	if err := reader.saveCompactionStatus(ctx, id, status); err != nil {
		t.Fatal(err)
	}
	pending, _ = db.GetState(ctx, "context:pending:"+id)
	var saved map[string]json.RawMessage
	if err := json.Unmarshal(pending, &saved); err != nil {
		t.Fatal(err)
	}
	if _, exists := saved["lastAttempt"]; exists {
		t.Fatal("receipt copied into pending state")
	}
	status, err = reader.CompactionStatus(ctx, id)
	if err != nil || !status.Pending || status.Status != "pending" || status.LastAttempt == nil {
		t.Fatalf("pending/automatic state conflated: %#v %v", status, err)
	}
}

func TestCompactionStatusSanitizesLegacyManualFailure(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	legacy := json.RawMessage(`{"status":"failed","pending":false,"lastError":"private legacy credential and transcript"}`)
	if err := db.PutState(ctx, "context:pending:"+id, legacy); err != nil {
		t.Fatal(err)
	}
	reader := &Engine{Store: db}
	status, err := reader.CompactionStatus(ctx, id)
	if err != nil || status.Status != "failed" || status.LastError == "" || status.LastAttempt != nil {
		t.Fatalf("legacy failure lost: %#v %v", status, err)
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private legacy") || strings.Contains(compactionDiagnostic(status), "private legacy") {
		t.Fatal("legacy secret exposed")
	}
	stored, err := db.GetState(ctx, "context:pending:"+id)
	if err != nil || string(stored) != string(legacy) {
		t.Fatal("read-only status rewrote legacy record")
	}
}

func TestPendingCompactionOverBudgetDoesNotRetryThroughAutomaticBuild(t *testing.T) {
	ctx := context.Background()
	foreground := 0
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		foreground++
		return provider.Result{}, nil
	}))
	calls := 0
	manager, err := contextmanager.New(diagnosticMemory{}, e.Store, func(context.Context, string) (string, error) {
		calls++
		return "", nil
	}, contextmanager.Config{ContextTokens: 24000, ReservedOutputTokens: 200, SafetyTokens: 100, TailTokens: 6100, SummaryBytes: 300})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	for i := 0; i < 12; i++ {
		if err := e.Store.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("h", 3000)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.requestCompaction(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	_, err = e.Respond(ctx, id, "continue")
	var invalid *contextmanager.CompactionError
	if !errors.As(err, &invalid) || calls != 1 || foreground != 0 {
		t.Fatalf("pending failure retried through Build: calls=%d foreground=%d err=%v", calls, foreground, err)
	}
	status, err := e.CompactionStatus(ctx, id)
	if err != nil || status.Pending || status.Status != "failed" || status.LastAttempt == nil || status.LastAttempt.Attempts != 1 {
		t.Fatalf("failure receipt not durable: %#v %v", status, err)
	}
}

func (m diagnosticMemory) SnapshotAt(ctx context.Context, revision string) (memory.Snapshot, error) {
	return m.Snapshot(ctx)
}

func (diagnosticMemory) Revision(ctx context.Context) (string, error) {
	return "test-revision", ctx.Err()
}
