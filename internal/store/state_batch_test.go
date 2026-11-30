package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestPutStatesAtomic(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PutStates(ctx, map[string]json.RawMessage{"projection": json.RawMessage(`"old"`), "receipt": json.RawMessage(`"old"`)}); err != nil {
		t.Fatal(err)
	}
	// Fail whichever update occurs second, independent of map iteration order.
	_, err = db.db.Exec(`CREATE TRIGGER fail_pair BEFORE UPDATE ON state WHEN (SELECT count(*) FROM state WHERE value='"new"')>0 BEGIN SELECT RAISE(ABORT, 'fixture failure'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.PutStates(ctx, map[string]json.RawMessage{"projection": json.RawMessage(`"new"`), "receipt": json.RawMessage(`"new"`)}); err == nil {
		t.Fatal("transaction should fail")
	}
	for _, key := range []string{"projection", "receipt"} {
		data, err := db.GetState(ctx, key)
		if err != nil || string(data) != `"old"` {
			t.Fatalf("partial publication %s %s %v", key, data, err)
		}
	}
}
