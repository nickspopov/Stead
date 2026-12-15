package engine

import (
	"context"
	"errors"

	"github.com/nickspopov/stead/internal/store"
)

// ResidentIngress reports identity even when Off so the transport can
// distinguish dormant routes from ordinary conversations. Only a positive
// epoch admits input; Slack connection state is not a routing decision.
func (e *Engine) ResidentIngress(ctx context.Context) (conversation string, epoch int64, dm, mentions bool, err error) {
	id, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return "", 0, false, false, nil
	}
	if err != nil {
		return "", 0, false, false, err
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil || state.Mode != store.ResidentOn {
		return id, 0, false, false, err
	}
	return id, state.Epoch, state.Settings.Slack.DM, state.Settings.Slack.Mentions, nil
}

// ResidentFinalPost resolves the committed decision, including after a restart.
func (e *Engine) ResidentFinalPost(ctx context.Context, key string) (string, bool, bool, error) {
	return e.Store.ResidentFinalPost(ctx, key)
}

// ResidentFailureNotice reports from committed state whether a failed run owes
// its Slack input the host failure notice.
func (e *Engine) ResidentFailureNotice(ctx context.Context, key string) (bool, error) {
	return e.Store.ResidentFailureNotice(ctx, key)
}
