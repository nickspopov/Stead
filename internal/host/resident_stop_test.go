package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
)

func TestStopRefusesOffResidentWithoutRecords(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	r, err := f.h.Stop(ctx, host.StopRequest{RequestID: "stopping", ConversationID: id})
	if err != nil || r.Status != host.ReceiptSettled {
		t.Fatalf("explicit stop during Stopping: %+v %v", r, err)
	}
	if err = f.e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	generation, err := f.e.ProcessGeneration(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := f.e.Store.GetState(ctx, "host/v1/stopped/"+id)
	if err != nil {
		t.Fatal(err)
	}
	for _, subtree := range []bool{false, true} {
		request := "off"
		if subtree {
			request = "off-subtree"
		}
		if _, err = f.h.Stop(ctx, host.StopRequest{RequestID: request, ConversationID: id, Subtree: subtree}); !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("subtree=%v: %v", subtree, err)
		}
		if raw, err := f.e.Store.GetState(ctx, "host/v1/request/"+request); err != nil || raw != nil {
			t.Fatalf("receipt written: %s %v", raw, err)
		}
	}
	if after, err := f.e.ProcessGeneration(ctx, id); err != nil || after != generation {
		t.Fatalf("generation %d -> %d: %v", generation, after, err)
	}
	if raw, err := f.e.Store.GetState(ctx, "host/v1/stopped/"+id); err != nil || string(raw) != string(marker) {
		t.Fatalf("stop record changed: %s -> %s: %v", marker, raw, err)
	}
}
