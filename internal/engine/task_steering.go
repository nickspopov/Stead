package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

// taskSteering is called with the active gate held, outside admitted tool batches.
func (e *Engine) taskSteering(ctx context.Context, conversation, run, primaryInputKey string) (bool, error) {
	if e.Tasks == nil {
		return false, nil
	}
	return e.Tasks.SteerExcept(ctx, conversation, primaryInputKey, func(key, text string, source store.Source) error {
		appended, err := e.Store.AppendRunMessage(ctx, run, key, store.Message{Role: "user", Text: input.Neutralize(text), Source: source})
		if appended > 0 {
			e.observeMessages(conversation, run, []store.Message{{ID: appended, Role: "user"}})
		}
		return err
	})
}
