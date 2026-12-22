package host_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// The parts of what is unseen come from two databases; one report clears both.
func TestAttentionOfRealRunsAndJobs(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		if strings.Contains(lastUser(r), "break") {
			return provider.Result{}, errors.New("synthetic provider failure")
		}
		return provider.Result{Text: "answer"}, nil
	}}, "")
	id := f.create(t, "create", "root")
	attention := func() host.Attention {
		t.Helper()
		all, err := f.h.Attention(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return all[id]
	}
	fail := func(want int64) host.Attention {
		t.Helper()
		if _, err := f.h.Tasks.Schedule(ctx, tasks.JobSpec{Name: "job", Prompt: "break", ConversationID: id, At: time.Now(), Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			failed, err := f.h.Tasks.FailedJobs(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if failed[id] == want {
				return attention()
			}
			if time.Now().After(end) {
				t.Fatalf("failed jobs %v, want %d", failed, want)
			}
		}
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "ask", ConversationID: id, Text: "question"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "ask", "completed")
	if a := attention(); a.MessageID == 0 || a.FailedRun != "" || a.FailedJob != 0 {
		t.Fatalf("a local answer: %+v", a)
	}
	a := fail(1)
	if a.MessageID == 0 || a.FailedRun == "" || a.FailedJob != 1 {
		t.Fatalf("a failed job: %+v", a)
	}
	if err := f.h.MarkSeen(ctx, id, store.Seen{MessageID: a.MessageID, RunID: a.FailedRun, FailedJob: a.FailedJob + 5}); err != nil {
		t.Fatal(err)
	}
	if a = attention(); a.MessageID != 0 || a.FailedRun != "" || a.FailedJob != 1 {
		t.Fatalf("a job position that does not exist: %+v", a)
	}
	if err := f.h.MarkSeen(ctx, id, store.Seen{FailedJob: 1}); err != nil {
		t.Fatal(err)
	}
	if a = attention(); a.FailedJob != 0 {
		t.Fatalf("a seen job: %+v", a)
	}

	background := func(request string, on bool) {
		t.Helper()
		if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: request, ConversationID: id, Background: on}); err != nil {
			t.Fatal(err)
		}
	}
	background("on", true)
	if a = fail(2); a != (host.Attention{}) {
		t.Fatalf("in Background: %+v", a)
	}
	background("off", false)
	if a = attention(); a.FailedRun != "" || a.FailedJob != 0 {
		t.Fatalf("after Background: %+v", a)
	}
	if a = fail(3); a.FailedRun == "" || a.FailedJob != 3 {
		t.Fatalf("a failure after Background: %+v", a)
	}
}

func TestMarkSeenRefusalsAndResidentOff(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	if err := f.h.Store.ImportArchive(ctx, []store.ArchiveConversation{{ID: "old", Messages: []store.Message{{Role: "user", Text: "archived", CreatedNS: 1}}}}); err != nil {
		t.Fatal(err)
	}
	root := f.create(t, "create", "root")
	child, err := f.h.Tasks.Spawn(ctx, root, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	archives, err := f.h.Store.ArchiveViews(ctx, 0, 1)
	if err != nil || len(archives) != 1 {
		t.Fatal(archives, err)
	}
	for id, want := range map[string]error{child.ID: host.ErrReadOnly, archives[0].ID: host.ErrReadOnly, "missing": host.ErrNotFound} {
		if err := f.h.MarkSeen(ctx, id, store.Seen{}); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", id, err, want)
		}
	}
	// The last replies of a Resident that was turned Off can still be read.
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := f.e.Store.StartResidentRunMessage(ctx, id, store.Message{Role: "user", Text: "q", Source: store.Source{Kind: "owner"}}, "local:1", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	final, err := f.e.Store.CompleteRun(ctx, run, store.Message{Role: "assistant", Text: "a"}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{store.ResidentOn, store.ResidentStopping}, {store.ResidentStopping, store.ResidentOff}} {
		if err = f.e.Store.TransitionResident(ctx, id, 1, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.h.MarkSeen(ctx, id, store.Seen{MessageID: final}); err != nil {
		t.Fatal(err)
	}
	if all, err := f.h.Attention(ctx, id); err != nil || all[id].MessageID != 0 {
		t.Fatalf("%+v, %v", all[id], err)
	}
}
