package acceptance_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/tasks"
)

func TestTasksRecoverCommittedChildFinalAndNotifyParentWithoutReplay(t *testing.T) {
	ctx := context.Background()
	runtime, history, root := taskRuntime(t)
	parent, err := runtime.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "tasks.sqlite")
	var mu sync.Mutex
	deliveries := []tasks.Delivery{}
	cfg := tasks.Config{Path: path, Engine: runtime, Workers: 1, Deliver: func(_ context.Context, d tasks.Delivery) error {
		mu.Lock()
		deliveries = append(deliveries, d)
		mu.Unlock()
		return nil
	}}
	service, err := tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	child, err := service.Spawn(ctx, parent, "gap-child", `{"mode":"tool","code":"gap_value = 42; gap_value"}`)
	if err != nil {
		t.Fatal(err)
	}
	assertTaskFixtureModel(t, ctx, runtime, child)
	ledger, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	var workID, prompt string
	if err = ledger.QueryRow("SELECT id,prompt FROM work WHERE conversation_id=?", child.ID).Scan(&workID, &prompt); err != nil {
		t.Fatal(err)
	}
	// Freeze the durable snapshot at claim -> real completed engine -> missing
	// tasks finish. No task worker is started until after the simulated crash.
	if _, err = ledger.Exec("UPDATE work SET status='running' WHERE id=?", workID); err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.Exec("UPDATE agents SET status='running' WHERE id=?", child.ID); err != nil {
		t.Fatal(err)
	}
	answer, err := runtime.RespondInput(ctx, child.ID, "task:"+workID, prompt)
	if err != nil {
		t.Fatal(err)
	}
	before, err := history.Messages(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	service, err = tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		children, e := service.Collect(ctx, parent)
		return e == nil && len(children) == 1 && children[0].Status == "completed" && children[0].Result == answer
	})
	eventually(t, func() bool { messages, e := history.Messages(ctx, parent); return e == nil && len(messages) >= 2 })
	// The parent's completion-notice turn is a host event: completed, not delivered.
	eventually(t, func() bool {
		var status, delivery string
		e := ledger.QueryRow("SELECT status,delivery_status FROM work WHERE conversation_id=?", parent).Scan(&status, &delivery)
		return e == nil && status == "completed" && delivery == ""
	})
	mu.Lock()
	if len(deliveries) != 0 {
		t.Fatalf("host-event notice turn delivered: %+v", deliveries)
	}
	mu.Unlock()
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := history.Messages(ctx, child.ID)
	if err != nil || len(after) != len(before) {
		t.Fatalf("child effects replayed: before=%d after=%d err=%v", len(before), len(after), err)
	}
	parentBefore, err := history.Messages(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	var notified int
	if err = ledger.QueryRow("SELECT notified FROM work WHERE id=?", workID).Scan(&notified); err != nil || notified != 1 {
		t.Fatalf("completion not durably notified: %d %v", notified, err)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	service, err = tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	parentAfter, err := history.Messages(ctx, parent)
	if err != nil || len(parentAfter) != len(parentBefore) {
		t.Fatalf("parent notified twice across restart: before=%d after=%d err=%v", len(parentBefore), len(parentAfter), err)
	}
}
