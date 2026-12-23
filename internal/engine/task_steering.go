package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// taskSteering is called with the active gate held, outside admitted tool
// batches, and appends steered task work to the run. A steered input shares
// the primary run's final, so it carries that run's route as it stands after
// absorbing the input (a parent's message makes a child's final notify the
// parent); route is updated for later rows and goal cues of the run.
func (e *Engine) taskSteering(ctx context.Context, conversation, run, primaryInputKey string, facts routeFacts, route *string) (bool, error) {
	// A Slack input to the Resident owns a single thread. Even when both
	// tasks have an empty delivery destination, local input cannot join it.
	if e.Tasks == nil || input.ResidentEpoch(ctx) != 0 {
		return false, nil
	}
	return e.Tasks.SteerExcept(ctx, conversation, primaryInputKey, func(key, text string, source store.Source, primary *tasks.FinalDelivery) error {
		if primary != nil {
			*route = replyRoute(*primary, facts)
		}
		text, err := e.withEventNote(ctx, input.Neutralize(text), *route, source)
		if err != nil {
			return err
		}
		var appended int64
		err = e.storeInput(ctx, conversation, key, store.Message{Role: "user", Text: text, Source: source}, func(m store.Message) (err error) {
			appended, err = e.Store.AppendRunMessage(ctx, run, key, m)
			return err
		})
		if appended > 0 {
			e.observeMessages(conversation, run, []store.Message{{ID: appended, Role: "user"}})
		}
		return err
	})
}
