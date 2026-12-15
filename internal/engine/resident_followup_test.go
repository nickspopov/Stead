package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// A later job answers the original input, not a more recent conversation
// partner. Reopen both databases before dispatch and drain a later sentinel
// even in the cancelled case so a missed wake cannot pass as cancellation.
func TestResidentFollowUpAcrossRestart(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%t", cancelled), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			history := filepath.Join(dir, "state.sqlite")
			mem := &stepMemory{revision: "rev-1"}
			open := func(p provider.Client) *Engine {
				e := residentStepEngine(t, history, mem, p, nil)
				var err error
				e.Tasks, err = tasks.Open(tasks.Config{Path: filepath.Join(dir, "tasks.sqlite"), Engine: e, ResidentEpoch: e.ResidentEpochAt, Workers: 1, PollInterval: 10 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			e := open(reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
				return provider.Result{Text: ""}, nil
			}))
			id, err := e.Store.CreateResident(ctx)
			if err != nil {
				t.Fatal(err)
			}
			const first = "slack:fixture:1"
			for i, text := range []string{"Come back with the result.", "Thanks, no reply needed."} {
				key := fmt.Sprintf("slack:fixture:%d", i+1)
				if _, err = e.RespondInput(input.WithResidentEpoch(ctx, 1), id, key, text); err != nil {
					t.Fatal(err)
				}
				if _, post, done, err := e.ResidentFinalPost(ctx, key); err != nil || post || !done {
					t.Fatal(post, done, err)
				}
			}
			target := inputID(t, e, id, "Come back")
			schedule := func(name string, at time.Time) tasks.Job {
				j, err := e.Tasks.Schedule(ctx, tasks.JobSpec{Name: name, Kind: "once", Prompt: name, Timezone: "UTC", ConversationID: id, At: at})
				if err != nil {
					t.Fatal(err)
				}
				return j
			}
			now := time.Now()
			job := schedule("return-result", now.Add(-time.Minute))
			sentinel := schedule("sentinel", now.Add(-time.Second))
			if cancelled {
				if err = e.Tasks.CancelJob(ctx, job.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err = e.Tasks.Close(); err != nil {
				t.Fatal(err)
			}
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			if err = e.Store.Close(); err != nil {
				t.Fatal(err)
			}
			e = open(reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
				last := r.Messages[len(r.Messages)-1]
				if last.Role == "user" && strings.HasPrefix(last.Text, "[job return-result]") {
					return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("answer", fmt.Sprintf("import stead; print(stead.resident.reply('result', to=%d))", target))}}, nil
				}
				return provider.Result{Text: "private journal"}, nil
			}))
			defer e.Tasks.Close()
			var sent []store.ResidentAction
			e.ResidentSend = func(_ context.Context, a store.ResidentAction, epoch int64) (string, error) {
				sent = append(sent, a)
				return "queued", nil
			}
			if err = e.Tasks.Start(ctx); err != nil {
				t.Fatal(err)
			}
			reviewWait(t, func() bool {
				rows, err := e.Tasks.Occurrences(ctx, sentinel.ID)
				if err != nil || len(rows) != 1 || rows[0].Status != "completed" {
					return false
				}
				// Due jobs can be claimed in either order after restart.
				if cancelled {
					return true
				}
				rows, err = e.Tasks.Occurrences(ctx, job.ID)
				return err == nil && len(rows) == 1 && rows[0].Status == "completed"
			})
			if err = e.Tasks.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			rows, err := e.Tasks.Occurrences(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cancelled {
				if len(rows) != 0 || len(sent) != 0 {
					t.Fatal(rows, sent)
				}
				return
			}
			if len(rows) != 1 || rows[0].Status != "completed" || len(sent) != 1 || sent[0].InputKey != first || sent[0].Text != "result" {
				t.Fatal(rows, sent)
			}
		})
	}
}
