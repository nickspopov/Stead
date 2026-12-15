package engine

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestResidentStopWaitsForHeldAdmission(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := routingEngine(t, db, t.TempDir(), &calls)
	stopped := make(chan error, 1)
	err = e.HoldResidentStop(func() error {
		go func() { stopped <- e.BeginResidentStop(ctx, id, 1) }()
		time.Sleep(50 * time.Millisecond)
		_, err := e.ResidentEpoch(ctx, id)
		return err
	})
	if err != nil {
		t.Fatalf("stop began while held: %v", err)
	}
	if err = <-stopped; err != nil {
		t.Fatal(err)
	}
	if state, err := db.Resident(ctx, id); err != nil || state.Mode != store.ResidentStopping {
		t.Fatalf("after release: %+v %v", state, err)
	}
}
