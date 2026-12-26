package engine

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/store"
)

func TestCompactionRequestReportsUnreadableResidentSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager, err := contextmanager.New(diagnosticMemory{}, db, func(context.Context, string) (string, error) { return "summary", nil }, contextmanager.Config{TailTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Context: manager, Config: Config{Provider: "test", Model: "test"}}
	defer e.Close()
	id, err := db.CreateResident(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec(`UPDATE resident SET settings='{"unknown":true}' WHERE conversation_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RequestCompaction(t.Context(), id, ""); err == nil || !strings.Contains(err.Error(), "resident settings:") {
		t.Fatalf("RequestCompaction error = %v, want the settings error", err)
	}
}
