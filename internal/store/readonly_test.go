package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReadOnlyStoreWithWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err = writer.PutState(ctx, "diagnostic", json.RawMessage(`{"status":"failed"}`)); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := reader.GetState(ctx, "diagnostic")
	if err != nil || string(data) != `{"status":"failed"}` {
		t.Fatalf("read: %s %v", data, err)
	}
	if err = reader.PutState(ctx, "diagnostic", json.RawMessage(`{}`)); err == nil {
		t.Fatal("read-only connection wrote state")
	}
	if err = writer.PutState(ctx, "diagnostic", json.RawMessage(`{"status":"completed"}`)); err != nil {
		t.Fatal(err)
	}
	data, err = reader.GetState(ctx, "diagnostic")
	if err != nil || string(data) != `{"status":"completed"}` {
		t.Fatalf("updated read: %s %v", data, err)
	}
}

func TestReadOnlyStoreDoesNotCreateOrMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if db, err := OpenReadOnly(path); err == nil {
		db.Close()
		t.Fatal("opened missing database")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("created database: %v", err)
	}
	// An empty SQLite file is readable but must not be initialized as an Stead store.
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.GetState(context.Background(), "diagnostic"); err == nil {
		t.Fatal("read-only opener initialized state schema")
	}
}
