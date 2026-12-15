package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/provider"
)

func TestResidentFailureNoticeFollowsAdmittedMode(t *testing.T) {
	ctx := t.Context()
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("synthetic provider failure")
	}), nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slack := input.WithResidentEpoch(ctx, 1)
	if _, err = e.RespondInput(slack, id, "slack:fixture:1", "auto"); err == nil {
		t.Fatal("provider failure not reported")
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	manual := state.Settings
	manual.AutoReply = false
	if err = e.Store.UpdateResidentSettings(ctx, id, 1, state.Settings, manual); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RespondInput(slack, id, "slack:fixture:2", "manual"); err == nil {
		t.Fatal("provider failure not reported")
	}
	for key, want := range map[string]bool{"slack:fixture:1": true, "slack:fixture:2": false, "slack:fixture:3": false} {
		if owed, err := e.ResidentFailureNotice(ctx, key); err != nil || owed != want {
			t.Fatalf("%s: owed=%v %v", key, owed, err)
		}
	}
}
