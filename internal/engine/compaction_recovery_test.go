package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// This fixture exceeds the selected model's input budget without making any
// single group too large to summarize. It includes completed historical effects.
func recoveryHistory(t *testing.T, e *Engine, id string) []store.Message {
	t.Helper()
	ctx := context.Background()
	var messages []store.Message
	for i := 0; i < 60; i++ {
		messages = append(messages, store.Message{Role: "user", Text: fmt.Sprintf("Evidence %d: %s", i, strings.Repeat("Decision made; 未完了の作業; evidence retained. ", 40))})
		if i%15 == 0 {
			messages = append(messages, store.Message{Role: "user", Text: fmt.Sprintf("Subagent worker-%d completed: %s", i/15+1, strings.Repeat("Check finished; evidence remains uncertain. ", 40))})
		}
		if i == 1 {
			messages = append(messages,
				store.Message{Role: "assistant", Text: "The historical effect already completed."},
				store.Message{Role: "assistant", ToolCallID: "historical-effect", ToolName: "python_repl", Arguments: `{"code":"raise RuntimeError('historical cells must never replay')"}`},
				store.Message{Role: "tool", ToolCallID: "historical-effect", ToolName: "python_repl", Text: `{"stdout":"effect already recorded","error":""}`})
		}
	}
	if _, err := e.Store.AppendBatch(ctx, id, messages); err != nil {
		t.Fatal(err)
	}
	history, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func recoveryEngine(t *testing.T) *Engine {
	t.Helper()
	e := taskEngine(t)
	e.Memory = compactionMemory(t)
	e.Models = []provider.Model{{Provider: e.Config.Provider, ID: e.Config.Model, ContextWindow: 65536}}
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	return e
}

func assertRecoveryHistory(t *testing.T, e *Engine, id string, before []store.Message, added int) {
	t.Helper()
	after, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before)+added || !reflect.DeepEqual(after[:len(before)], before) {
		t.Fatal("compaction changed canonical history or replayed a historical effect")
	}
	if e.get(id).kernel != nil {
		t.Fatal("compaction started a kernel to replay historical tool cells")
	}
}

func TestCompactionRecoveryRealEngineParentAndChildren(t *testing.T) {
	ctx := context.Background()
	e := recoveryEngine(t)
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{parent}
	for _, name := range []string{"research", "review", "verification", "documentation"} {
		child, err := e.Tasks.Spawn(ctx, parent, name, "synthetic child task")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, child.ID)
	}
	for index, id := range ids {
		t.Run(fmt.Sprintf("conversation-%d", index), func(t *testing.T) {
			before := recoveryHistory(t, e, id)
			summaries, foreground := 0, 0
			e.Provider = reviewProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
				if request.ToolsDisabled {
					summaries++
					if request.MaxOutputTokens == nil || *request.MaxOutputTokens <= 0 {
						t.Fatal("summary request omitted its separate generation allowance")
					}
					if request.Purpose != "summary" || request.Thinking != "" {
						t.Fatal("summary request inherited foreground reasoning instead of selecting summary policy")
					}
					if len(request.Messages) != 1 {
						t.Fatal("summary is not a separate text-only request")
					}
					if summaries <= 2 && !strings.Contains(request.Messages[0].Text, "historical-effect") {
						t.Fatal("repair dropped the original source prefix")
					}
					if summaries == 1 {
						return provider.Result{Text: strings.Repeat("ω", 65536)}, nil
					}
					return provider.Result{Text: "Decision saved. Historical effect completed; unfinished work remains uncertain."}, nil
				}
				foreground++
				if summaries < 2 || !strings.Contains(request.System, "Historical effect completed") {
					t.Fatal("foreground ran without a validated repaired summary")
				}
				for _, message := range request.Messages {
					if message.ToolCallID == "historical-effect" {
						t.Fatal("summarized history leaked into active provider history")
					}
				}
				return provider.Result{Text: "recovered"}, nil
			})
			answer, err := e.Respond(ctx, id, "Continue without repeating completed effects.")
			if err != nil || answer != "recovered" || foreground != 1 {
				t.Fatalf("recovery answer=%q summaries=%d foreground=%d error=%v", answer, summaries, foreground, err)
			}
			assertRecoveryHistory(t, e, id, before, 2)
			manifest, err := e.Context.LastManifest(ctx, id)
			if err != nil || manifest.SummaryThrough == 0 || manifest.Budget.EstimatedInputTokens > manifest.Budget.InputLimit {
				t.Fatalf("recovery did not produce a bounded durable projection: %+v %v", manifest, err)
			}
		})
	}
}

func TestCompactionRecoveryTwiceInvalidBlocksForeground(t *testing.T) {
	for _, scenario := range []struct {
		invalid string
		manual  bool
	}{{"oversized", false}, {"empty", false}, {"oversized", true}, {"empty", true}} {
		t.Run(fmt.Sprintf("%s/manual-%t", scenario.invalid, scenario.manual), func(t *testing.T) {
			invalid := scenario.invalid
			ctx := context.Background()
			e := recoveryEngine(t)
			id, err := e.StartConversation(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Keep an existing valid projection, not just an absent state key.
			if _, err := e.Context.Build(ctx, id, "baseline"); err != nil {
				t.Fatal(err)
			}
			projectionBefore, err := e.Store.GetState(ctx, "context:projection:"+id)
			if err != nil {
				t.Fatal(err)
			}
			before := recoveryHistory(t, e, id)
			summaries, foreground := 0, 0
			e.Provider = reviewProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
				if !request.ToolsDisabled {
					foreground++
					return provider.Result{Text: "must not run"}, nil
				}
				summaries++
				if invalid == "empty" {
					return provider.Result{Text: " \n\t"}, nil
				}
				return provider.Result{Text: strings.Repeat("界", 65536)}, nil
			})
			if scenario.manual {
				if _, err := e.requestCompaction(ctx, id, "Keep completed effects and uncertainty."); err != nil {
					t.Fatal(err)
				}
			}
			_, err = e.Respond(ctx, id, "Continue safely.")
			var compactErr *contextmanager.CompactionError
			if !errors.As(err, &compactErr) || compactErr.Kind != invalid || compactErr.Attempts != 2 {
				t.Fatalf("two invalid summaries did not produce typed diagnostics: %v", err)
			}
			if summaries != 2 || foreground != 0 {
				t.Fatalf("expected one repair and no foreground request; summaries=%d foreground=%d", summaries, foreground)
			}
			assertRecoveryHistory(t, e, id, before, 1)
			projectionAfter, err := e.Store.GetState(ctx, "context:projection:"+id)
			if err != nil || !bytes.Equal(projectionBefore, projectionAfter) {
				t.Fatal("failed repair advanced or replaced the previous valid projection")
			}
			// The diagnostic reader has no provider, context manager, or memory.
			reader := &Engine{Store: e.Store}
			status, err := reader.CompactionStatus(ctx, id)
			if err != nil || status.LastAttempt == nil || status.LastAttempt.Status != "failed" || status.LastAttempt.Attempts != 2 {
				t.Fatalf("automatic failure lacks durable attempt diagnostics: %+v %v", status, err)
			}
			diagnostic, err := json.Marshal(status.LastAttempt)
			if err != nil || bytes.Contains(diagnostic, []byte("Evidence 0")) || bytes.Contains(diagnostic, []byte("界界")) {
				t.Fatal("diagnostics copied source or invalid summary content")
			}
			if summaries != 2 || foreground != 0 {
				t.Fatal("reading diagnostics invoked the provider")
			}
			// Failure must not poison the next owner turn or require history deletion.
			e.Provider = reviewProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
				if request.ToolsDisabled {
					summaries++
					return provider.Result{Text: "Completed effects retained; unresolved work remains."}, nil
				}
				foreground++
				return provider.Result{Text: "recovered on next turn"}, nil
			})
			answer, err := e.Respond(ctx, id, "Try again with a valid summary.")
			if err != nil || answer != "recovered on next turn" || foreground != 1 || summaries <= 2 {
				t.Fatalf("subsequent turn failed: answer=%q summaries=%d foreground=%d error=%v", answer, summaries, foreground, err)
			}
			assertRecoveryHistory(t, e, id, before, 3)
			status, err = reader.CompactionStatus(ctx, id)
			if err != nil || status.LastAttempt == nil || status.LastAttempt.Status != "completed" {
				t.Fatalf("successful next turn left stale failure diagnostics: %+v %v", status, err)
			}
		})
	}
}
