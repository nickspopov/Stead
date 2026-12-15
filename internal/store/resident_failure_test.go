package store

import (
	"context"
	"testing"
)

func TestResidentFailureNoticeOnlyForFailedAutoDirectInput(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		auto   bool
		key    string
		source Source
		status string
		act    bool
		owed   bool
	}{
		{"auto failed", true, "slack:l:1", slackOwner, "failed", false, true},
		{"auto failed peer", true, "slack:l:2", slackPeer, "failed", false, true},
		{"manual failed", false, "slack:l:3", slackOwner, "failed", false, false},
		{"auto cancelled (stop or self-off)", true, "slack:l:4", slackOwner, "cancelled", false, false},
		{"auto completed", true, "slack:l:5", slackOwner, "completed", false, false},
		{"auto failed after an action", true, "slack:l:6", slackOwner, "failed", true, false},
		{"attachment update", true, "slack:l:7", Source{Kind: "owner", Via: "slack", Relation: "owner", Event: "attachment-update"}, "failed", false, false},
		{"host event", true, "task:w1", heartbeat, "failed", false, false},
		{"still running", true, "slack:l:8", slackOwner, "", false, false},
	}
	for _, c := range cases {
		run, _ := residentRun(t, s, id, c.auto, c.key, c.source)
		if c.act {
			if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "r/" + run, RunID: run, Kind: "reaction", Text: "eyes"}); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		if c.status != "" {
			if err = s.FinishRun(ctx, run, c.status, nil); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		if owed, err := s.ResidentFailureNotice(ctx, c.key); err != nil || owed != c.owed {
			t.Fatalf("%s: owed=%v %v", c.name, owed, err)
		}
	}
	ordinary := conversation(t, s)
	run, _, err := s.StartRunMessage(ctx, ordinary, Message{Role: "user", Text: "x", Source: slackOwner}, "slack:l:9")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, run, "failed", nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"slack:l:9", "slack:l:missing"} {
		if owed, err := s.ResidentFailureNotice(ctx, key); owed || err != nil {
			t.Fatalf("%s: owed=%v %v", key, owed, err)
		}
	}
}
