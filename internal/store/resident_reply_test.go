package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

var (
	slackOwner = Source{Kind: "owner", Via: "slack", Relation: "owner"}
	slackPeer  = Source{Kind: "channel", Via: "slack", Relation: "peer"}
	localOwner = Source{Kind: "owner", Via: "local"}
	heartbeat  = Source{Kind: "job", Name: "beat", JobKind: "heartbeat"}
)

func residentRun(t *testing.T, s *Store, id string, auto bool, key string, source Source) (string, int64) {
	t.Helper()
	run, message, err := s.StartResidentRunMessage(context.Background(), id, Message{Role: "user", Text: "in", Source: source}, key, 1, auto)
	if err != nil {
		t.Fatal(err)
	}
	return run, message
}

func finish(t *testing.T, s *Store, run, text string) {
	t.Helper()
	if err := s.FinishRun(context.Background(), run, "completed", &Message{Role: "assistant", Text: text}); err != nil {
		t.Fatal(err)
	}
}

func TestResidentRunAdmissionChecksEpochAndSnapshotsMode(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.StartResidentRunMessage(ctx, id, Message{Role: "user", Text: "x", Source: slackOwner}, "slack:l:1", 2, true); !errors.Is(err, ErrResidentNotOn) {
		t.Fatalf("stale epoch: %v", err)
	}
	if _, _, err = s.StartResidentRunMessage(ctx, conversation(t, s), Message{Role: "user", Text: "x"}, "", 1, true); !errors.Is(err, ErrResidentNotOn) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	run, _ := residentRun(t, s, id, true, "slack:l:1", slackOwner)
	if again, _, err := s.StartResidentRunMessage(ctx, id, Message{Role: "user", Text: "x", Source: slackOwner}, "slack:l:1", 1, true); again != run || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("duplicate key %q %v", again, err)
	}
	state, _ := s.Resident(ctx, id)
	next := state.Settings
	next.AutoReply = false
	if err = s.UpdateResidentSettings(ctx, id, 1, state.Settings, next); err != nil {
		t.Fatal(err)
	}
	finish(t, s, run, "answer")
	if err = s.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.StartResidentRunMessage(ctx, id, Message{Role: "user", Text: "x", Source: localOwner}, "", 1, true); !errors.Is(err, ErrResidentNotOn) {
		t.Fatalf("stopping: %v", err)
	}
	_ = s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if text, post, completed, err := s.ResidentFinalPost(ctx, "slack:l:1"); text != "answer" || !post || !completed || err != nil {
		t.Fatalf("admitted auto after settings change and reopen: %q %v %v %v", text, post, completed, err)
	}
	var messages int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM messages").Scan(&messages)
	if messages != 2 {
		t.Fatalf("refused admissions wrote rows: %d", messages)
	}
}

func TestResidentFinalPostIsDecidedAtFinish(t *testing.T) {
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
		final  string
		react  bool
		post   bool
	}{
		{"auto owner", true, "slack:l:1", slackOwner, "hi", false, true},
		{"auto peer", true, "slack:l:2", slackPeer, "hi", false, true},
		{"whitespace final", true, "slack:l:3", slackOwner, " \n\t", false, false},
		{"manual", false, "slack:l:4", slackOwner, "hi", false, false},
		{"explicit reaction first", true, "slack:l:5", slackOwner, "hi", true, false},
		{"attachment update", true, "slack:l:6", Source{Kind: "owner", Via: "slack", Relation: "owner", Event: "attachment-update"}, "hi", false, false},
		{"unchecked slack sender", true, "slack:l:7", Source{Kind: "owner", Via: "slack"}, "hi", false, false},
		{"key and channel disagree", true, "slack:l:8", localOwner, "hi", false, false},
		{"host event", true, "task:w1", heartbeat, "hi", false, false},
	}
	for _, c := range cases {
		run, _ := residentRun(t, s, id, c.auto, c.key, c.source)
		if c.react {
			if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "r/" + run, RunID: run, Kind: "reaction", Text: "eyes"}); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		finish(t, s, run, c.final)
		text, post, completed, err := s.ResidentFinalPost(ctx, c.key)
		if err != nil || !completed || post != c.post || post && text != c.final || !post && text != "" {
			t.Fatalf("%s: %q post=%v completed=%v %v", c.name, text, post, completed, err)
		}
	}
	ordinary := conversation(t, s)
	run, _, err := s.StartRunMessage(ctx, ordinary, Message{Role: "user", Text: "x", Source: slackOwner}, "slack:l:9")
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, run, "")
	if text, post, completed, err := s.ResidentFinalPost(ctx, "slack:l:9"); text != "" || !post || !completed || err != nil {
		t.Fatalf("ordinary run keeps posting: %q %v %v %v", text, post, completed, err)
	}
	if _, err := s.ResidentRun(ctx, run); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary run view: %v", err)
	}
	if _, post, completed, err := s.ResidentFinalPost(ctx, "slack:l:missing"); post || completed || err != nil {
		t.Fatalf("unknown key: %v %v %v", post, completed, err)
	}
}

func TestResidentActionTargets(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other := conversation(t, s)
	otherRun, otherInput, _ := s.StartRunMessage(ctx, other, Message{Role: "user", Text: "x", Source: localOwner}, "")

	// A manual Slack run with one steered Slack input has two audiences.
	thread, threadInput := residentRun(t, s, id, false, "slack:l:1", slackOwner)
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a0", RunID: thread, Kind: "message", Text: "ok"}); err != nil {
		t.Fatalf("single Slack target: %v", err)
	}
	if _, err = s.AppendRunMessage(ctx, thread, "slack:l:2", Message{Role: "user", Text: "more", Source: slackOwner}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a1", RunID: thread, Kind: "message", Text: "ok"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("two Slack inputs: %v", err)
	}
	finish(t, s, thread, "summary")

	// A keyless local run: the target is the input row itself.
	local, localInput := residentRun(t, s, id, true, "", localOwner)
	a, created, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a2", RunID: local, Kind: "message", Text: "done"})
	if err != nil || !created || a.TargetMessageID != localInput || a.Audience != "local" || a.InputKey != "" {
		t.Fatalf("keyless local %+v %v %v", a, created, err)
	}
	finish(t, s, local, "also done")

	// A heartbeat run answers the earlier thread explicitly; without a target
	// it may only write locally.
	beat, _ := residentRun(t, s, id, true, "task:beat", heartbeat)
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a3", RunID: beat, Kind: "reaction", Text: "eyes"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reaction without target: %v", err)
	}
	note, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a4", RunID: beat, Kind: "message", Text: "note"})
	if err != nil || note.Audience != "local" || note.TargetMessageID != 0 {
		t.Fatalf("heartbeat local note %+v %v", note, err)
	}
	back, created, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a5", RunID: beat, Kind: "message", Text: "result", TargetMessageID: threadInput})
	if err != nil || !created || back.Audience != "slack" || back.InputKey != "slack:l:1" {
		t.Fatalf("come back to thread %+v %v", back, err)
	}
	if again, created, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a5", RunID: beat, Kind: "message", Text: "result"}); err != nil || created || !reflect.DeepEqual(again, back) {
		t.Fatalf("idempotent repeat %+v %v %v", again, created, err)
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a5", RunID: beat, Kind: "message", Text: "changed"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("conflicting repeat: %v", err)
	}
	var beatInput, finalRow int64
	_ = s.db.QueryRow("SELECT input_message_id FROM runs WHERE id=?", beat).Scan(&beatInput)
	_ = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", thread).Scan(&finalRow)
	for name, target := range map[string]int64{"host event row": beatInput, "other conversation": otherInput, "assistant row": finalRow, "missing": 1 << 40} {
		if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "bad/" + name, RunID: beat, Kind: "message", Text: "x", TargetMessageID: target}); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a6", RunID: otherRun, Kind: "message", Text: "x"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("ordinary run: %v", err)
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a7", RunID: local, Kind: "message", Text: "x"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("finished run: %v", err)
	}
	if err = s.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a8", RunID: beat, Kind: "message", Text: "x"}); !errors.Is(err, ErrResidentNotOn) {
		t.Fatalf("stopping: %v", err)
	}
	finish(t, s, beat, "heartbeat text")

	view, err := s.ResidentRun(ctx, thread)
	if err != nil || view.Reply != "manual" || view.FinalTargetID != 0 || len(view.Inputs) != 2 || len(view.Actions) != 1 || len(view.Answers) != 2 {
		t.Fatalf("thread view %+v %v", view, err)
	}
	if view.Inputs[0].Outcome != "replied" || view.Inputs[1].Outcome != "unsent" {
		t.Fatalf("thread outcomes %+v", view.Inputs)
	}
	if view, err = s.ResidentRun(ctx, local); err != nil || view.FinalTargetID != 0 || view.Inputs[0].Outcome != "replied" {
		t.Fatalf("explicit reply suppresses the auto final %+v %v", view, err)
	}
	if view, err = s.ResidentRun(ctx, beat); err != nil || len(view.Inputs) != 0 || len(view.Actions) != 2 || view.FinalTargetID != 0 {
		t.Fatalf("heartbeat view %+v %v", view, err)
	}
	page, err := s.ResidentActions(ctx, id, a.Seq, 2)
	if err != nil || len(page) != 2 || page[0].ID != "a4" || page[1].ID != "a5" {
		t.Fatalf("history page %+v %v", page, err)
	}
}

func TestOrdinaryPurgeUnaffectedByReplySchema(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	run, _, err := s.StartRunMessage(ctx, id, Message{Role: "user", Text: "x"}, "local:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendRunMessage(ctx, run, "local:2", Message{Role: "user", Text: "y"}); err != nil {
		t.Fatal(err)
	}
	finish(t, s, run, "z")
	if err = s.PurgeConversation(ctx, id); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := s.InputReceipt(ctx, "local:2"); status != "unknown" {
		t.Fatalf("purged input still admitted: %s", status)
	}
}
