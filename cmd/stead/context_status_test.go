package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

func TestContextStatusWhileRuntimeOwnsHome(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	// No config, provider or kernel is needed to inspect persisted diagnostics.
	var output, diagnostic bytes.Buffer
	if err = contextStatusCommandIO(ctx, []string{"status", "--home", home, "--conversation", id}, &output, &diagnostic); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Conversation string `json:"conversation"`
		Compaction   struct {
			Status string `json:"status"`
		} `json:"compaction"`
	}
	if err = json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Conversation != id || result.Compaction.Status != "idle" {
		t.Fatalf("unexpected result %s", output.String())
	}
	if _, err = service.Acquire(home); err == nil {
		t.Fatal("status released runtime ownership")
	}
	// Automatic receipts are visible without a pending explicit compaction.
	if err = db.PutState(ctx, "context:compaction:"+id, json.RawMessage(`{"status":"failed","kind":"oversized","summaryBytes":5000,"limitBytes":4096,"attempts":2,"through":7}`)); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err = contextStatusCommandIO(ctx, []string{"status", "--home", home, "--conversation", id}, &output, &diagnostic); err != nil {
		t.Fatal(err)
	}
	var receiptView struct {
		Compaction struct {
			Status      string `json:"status"`
			LastAttempt struct {
				Kind     string `json:"kind"`
				Attempts int    `json:"attempts"`
			} `json:"lastAttempt"`
		} `json:"compaction"`
	}
	if err = json.Unmarshal(output.Bytes(), &receiptView); err != nil || receiptView.Compaction.Status != "idle" || receiptView.Compaction.LastAttempt.Kind != "oversized" || receiptView.Compaction.LastAttempt.Attempts != 2 {
		t.Fatalf("missing automatic receipt %s %v", output.String(), err)
	}
	// A nonexistent conversation must not be created by a status lookup.
	if err = contextStatusCommandIO(ctx, []string{"status", "--home", home, "--conversation", "missing"}, &bytes.Buffer{}, &diagnostic); err == nil {
		t.Fatal("unknown conversation accepted")
	}
	ids, err := db.ListConversations(ctx)
	if err != nil || len(ids) != 1 {
		t.Fatalf("conversation mutation: %v %v", ids, err)
	}
}

func TestContextStatusDoesNotInitializeHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	err := contextStatusCommandIO(context.Background(), []string{"status", "--home", home, "--conversation", "missing"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("missing home accepted")
	}
	if _, err = os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("created home: %v", err)
	}
}
