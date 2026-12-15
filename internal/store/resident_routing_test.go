package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestBeginResidentStopClearsRoutingAndRecordsBackup(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defaults := DefaultResidentSettings()
	routed := defaults
	routed.Slack = ResidentSlack{DM: true, Mentions: true}
	if err = s.UpdateResidentSettings(ctx, id, 1, defaults, routed); err != nil {
		t.Fatal(err)
	}
	backup := &ResidentRoutingBackup{Conversation: id, Epoch: 1, Path: "/agent/resident/slack-routing-1.json"}
	if err = s.BeginResidentStop(ctx, ordinary, 1, ResidentSlack{}, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// An edit of another setting between the caller's read and the stop is kept;
	// a change of the backed-up flags refuses the stop.
	edited := routed
	edited.Prompt = "edited meanwhile"
	if err = s.UpdateResidentSettings(ctx, id, 1, routed, edited); err != nil {
		t.Fatal(err)
	}
	if err = s.BeginResidentStop(ctx, id, 1, ResidentSlack{DM: true}, backup); !errors.Is(err, ErrInvalidState) {
		t.Fatal(err)
	}
	if state, err := s.Resident(ctx, id); err != nil || state.Mode != ResidentOn || state.Settings != edited {
		t.Fatal(state, err)
	}
	if _, _, err = s.ResidentRoutingBackup(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = s.BeginResidentStop(ctx, id, 1, routed.Slack, backup); err != nil {
		t.Fatal(err)
	}
	want := edited
	want.Slack = ResidentSlack{}
	if state, err := s.Resident(ctx, id); err != nil || state.Mode != ResidentStopping || state.Epoch != 1 || state.Settings != want {
		t.Fatal(state, err)
	}
	if got, noted, err := s.ResidentRoutingBackup(ctx); err != nil || got != *backup || noted != 0 {
		t.Fatal(got, noted, err)
	}
	if err = s.BeginResidentStop(ctx, id, 1, ResidentSlack{}, nil); !errors.Is(err, ErrInvalidState) {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{ResidentStopping, ResidentOff}, {ResidentOff, ResidentOn}} {
		if err = s.TransitionResident(ctx, id, 1, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.PutStates(ctx, map[string]json.RawMessage{ResidentRoutingNotedKey: json.RawMessage("1")}); err != nil {
		t.Fatal(err)
	}
	// A stop with nothing routed keeps the last useful backup.
	if err = s.BeginResidentStop(ctx, id, 2, ResidentSlack{}, nil); err != nil {
		t.Fatal(err)
	}
	if got, noted, err := s.ResidentRoutingBackup(ctx); err != nil || got != *backup || noted != 1 {
		t.Fatal(got, noted, err)
	}
}
