package engine

import (
	"context"
	"errors"
	"github.com/nickspopov/stead/internal/store"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/provider"
)

func TestResidentIngressRejectsStaleAndMisdirectedInput(t *testing.T) {
	ctx := t.Context()
	e, ordinary := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		t.Fatal("provider reached")
		return provider.Result{}, nil
	}))
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale := input.WithResidentEpoch(ctx, 1)
	check := func(target string) {
		t.Helper()
		if _, err := e.RespondInput(stale, target, "slack:fixture:1", "private input"); !errors.Is(err, input.ErrResidentFenced) {
			t.Fatalf("fence %v", err)
		}
		if rows, err := e.Store.Messages(ctx, target); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
	}
	check(ordinary)
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	check(id)
	if err = e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	check(id)
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	check(id)
	if current, epoch, dm, mentions, err := e.ResidentIngress(ctx); err != nil || current != id || epoch != 2 || dm || mentions {
		t.Fatal(current, epoch, dm, mentions, err)
	}
}

func TestResidentRoutingNoteWaitsForAcceptedStep(t *testing.T) {
	ctx := t.Context()
	var systems []string
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		systems = append(systems, r.System)
		if len(systems) == 1 {
			return provider.Result{}, errors.New("synthetic failure")
		}
		return provider.Result{Text: "ok"}, nil
	}), nil)
	e.Config.BoardHome = t.TempDir()
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setResidentSlack(t, e.Store, id, 1, store.ResidentSlack{DM: true})
	residentOffOn(t, e, id, 1)
	backup, _, err := e.Store.ResidentRoutingBackup(ctx)
	if err != nil || len(systems) != 0 {
		t.Fatal(backup, err, len(systems))
	}
	for i := range 3 {
		_, err = e.Respond(ctx, id, "test")
		if (err != nil) != (i == 0) || len(systems) != i+1 {
			t.Fatal(i, err, len(systems))
		}
		if strings.Contains(systems[i], backup.Path) != (i < 2) {
			t.Fatalf("attempt %d: unexpected routing note", i)
		}
		_, noted, err := e.Store.ResidentRoutingBackup(ctx)
		if err != nil || (noted == backup.Epoch) != (i > 0) {
			t.Fatal(i, noted, err)
		}
	}
}
