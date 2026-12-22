package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// noticeProvider answers by the newest message: "fail" fails the run,
// "cancel" cancels it, "silent" ends with a blank final.
func noticeProvider(_ context.Context, r provider.Request) (provider.Result, error) {
	last := r.Messages[len(r.Messages)-1].Text
	switch {
	case strings.Contains(last, "fail"):
		return provider.Result{}, errors.New("synthetic provider failure")
	case strings.Contains(last, "cancel"):
		return provider.Result{}, context.Canceled
	case strings.Contains(last, "silent"):
		return provider.Result{Text: " \n"}, nil
	}
	return provider.Result{Text: "answer"}, nil
}

// lastFinish returns the notice of the newest run.finished event.
func lastFinish(t *testing.T, seen *recorder) (string, string) {
	t.Helper()
	for i := len(seen.events) - 1; i >= 0; i-- {
		if event := seen.events[i]; event.Kind == EventRunFinished {
			return event.Status, event.Notice
		}
	}
	t.Fatal("no run.finished")
	return "", ""
}

func TestRunNoticeFollowsLocalReplyRoute(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	seen := &recorder{}
	e.Provider, e.Observer = reviewProvider(noticeProvider), seen
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, id, "worker", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ conversation, key, text, status, notice string }{
		{id, "", "question", "completed", NoticeReply},
		{id, "", "silent", "completed", ""},
		{id, "", "fail", "failed", NoticeFailed},
		{id, "", "cancel", "cancelled", ""},
		{id, "slack:C:1", "question", "completed", ""},
		{id, "slack:C:2", "fail", "failed", ""},
		{child.ID, "", "question", "completed", ""},
		{child.ID, "", "fail", "failed", ""},
	} {
		_, _ = e.RespondInput(ctx, c.conversation, c.key, c.text)
		if status, notice := lastFinish(t, seen); status != c.status || notice != c.notice {
			t.Fatalf("%+v: status=%q notice=%q", c, status, notice)
		}
		// The record says the same as the event, for clients that missed it.
		unseen, err := e.Store.Unseen(ctx, c.conversation)
		if err != nil {
			t.Fatal(err)
		}
		final := unseen[c.conversation].MessageID
		if (final != 0) != (c.notice == NoticeReply) {
			t.Fatalf("%+v: unseen reply %d", c, final)
		}
		if _, err = e.Store.MarkSeen(ctx, c.conversation, store.Seen{MessageID: final}); err != nil {
			t.Fatal(err)
		}
	}
}

// A failure notice needs a direct local owner input: purely background work
// owes none, and owner input steered into it does.
func TestFailureNoticeNeedsLocalOwnerInput(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{Store: db}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := db.StartRunMessage(ctx, id, store.Message{Role: "user", Text: "[bash-done] x", Source: store.Source{Kind: "host", Event: "bash-done"}}, "task:w1")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.failureNotice(ctx, run); got != "" {
		t.Fatalf("background failure notice %q", got)
	}
	if _, err = db.AppendRunMessage(ctx, run, "task:w2", store.Message{Role: "user", Text: "also this", Source: store.Source{Kind: "owner"}}); err != nil {
		t.Fatal(err)
	}
	if got := e.failureNotice(ctx, run); got != NoticeFailed {
		t.Fatalf("failure with steered owner input: notice %q", got)
	}
}

func TestResidentRunNoticeIsFailureOnly(t *testing.T) {
	ctx := t.Context()
	seen := &recorder{}
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, reviewProvider(noticeProvider), nil)
	e.Observer = seen
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check := func(text, status, notice string) {
		t.Helper()
		_, _ = e.Respond(ctx, id, text)
		if gotStatus, got := lastFinish(t, seen); gotStatus != status || got != notice {
			t.Fatalf("%s: status=%q notice=%q", text, gotStatus, got)
		}
	}
	check("question", "completed", "")
	check("fail", "failed", NoticeFailed)
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	manual := state.Settings
	manual.AutoReply = false
	if err = e.Store.UpdateResidentSettings(ctx, id, 1, state.Settings, manual); err != nil {
		t.Fatal(err)
	}
	check("fail", "failed", NoticeFailed)
	check("question", "completed", "")
}
