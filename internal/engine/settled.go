package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/nickspopov/stead/internal/store"
)

// Settlement is one coherent observation of a conversation's subtree.
// Reasons lists what keeps its work unfinished: "run" (an active run of it
// or a descendant), "work" (admitted input, task work or a subagent's parent
// notice in its subtree) and "shells" (a running ordinary process, or a
// finished one whose completion notice is pending, anywhere in the subtree).
// Empty means settled: nothing will wake the conversation except new input
// or a schedule. View is the conversation's newest run and message, read in
// the same observation.
type Settlement struct {
	Reasons []string
	View    store.ConversationView
}

// settlementAttempts bounds retries of an observation that raced with a commit.
const settlementAttempts = 10

// afterProcessRead is a test hook between the process and the task reads.
var afterProcessRead func()

// Settlement observes id's subtree. The process, task and conversation stores
// are separate databases, so the reads are bracketed by their versions: a
// settled answer is returned only when no store committed anything during the
// observation; an unsettled one may be returned at once. extra runs inside
// the same bracket (the host reads its stop record there).
func (e *Engine) Settlement(ctx context.Context, id string, extra func(context.Context) error) (Settlement, error) {
	for attempt := 1; ; attempt++ {
		before, err := e.versions(ctx)
		if err != nil {
			return Settlement{}, err
		}
		observed, err := e.observeSettlement(ctx, id)
		if err == nil && extra != nil {
			err = extra(ctx)
		}
		if err != nil {
			return Settlement{}, err
		}
		after, err := e.versions(ctx)
		if err != nil {
			return Settlement{}, err
		}
		if len(observed.Reasons) > 0 || slices.Equal(before, after) {
			return observed, nil
		}
		if attempt == settlementAttempts {
			return Settlement{Reasons: []string{"changing"}, View: observed.View}, nil
		}
	}
}

func (e *Engine) versions(ctx context.Context) ([]string, error) {
	var reads []func(context.Context) (string, error)
	if e.Store != nil {
		reads = append(reads, e.Store.Version)
	}
	if e.Tasks != nil {
		reads = append(reads, e.Tasks.Version)
	}
	if e.Processes != nil {
		reads = append(reads, e.Processes.Version)
	}
	out := make([]string, len(reads))
	for i, read := range reads {
		v, err := read(ctx)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (e *Engine) observeSettlement(ctx context.Context, id string) (Settlement, error) {
	ids := []string{id}
	var err error
	if e.Tasks != nil {
		if ids, err = e.Tasks.Subtree(ctx, id); err != nil {
			return Settlement{}, err
		}
	}
	var out Settlement
	if e.Processes != nil {
		for _, owner := range ids {
			generation, err := e.ProcessGeneration(ctx, owner)
			if err != nil {
				return Settlement{}, err
			}
			busy, err := e.Processes.Unsettled(ctx, owner, generation)
			if err != nil {
				return Settlement{}, err
			}
			if busy {
				out.Reasons = append(out.Reasons, "shells")
				break
			}
		}
	}
	if afterProcessRead != nil {
		afterProcessRead()
	}
	if e.Tasks != nil {
		busy, err := e.Tasks.SubtreeUnsettled(ctx, id)
		if err != nil {
			return Settlement{}, err
		}
		if busy {
			out.Reasons = append(out.Reasons, "work")
		}
	}
	for _, owner := range ids {
		_, status, err := e.Store.LatestRun(ctx, owner)
		if errors.Is(err, store.ErrNotFound) {
			continue // a subagent that has not started yet
		}
		if err != nil {
			return Settlement{}, err
		}
		if status == "running" {
			out.Reasons = append(out.Reasons, "run")
			break
		}
	}
	if out.View, err = e.Store.ConversationView(ctx, id); err != nil {
		return Settlement{}, err
	}
	slices.Sort(out.Reasons)
	return out, nil
}
