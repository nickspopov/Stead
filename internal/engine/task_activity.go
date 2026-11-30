package engine

import (
	"context"
	"errors"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func (e *Engine) enrichAgentActivity(ctx context.Context, agent *tasks.Agent) error {
	activity, elapsed, err := e.Tasks.Activity(ctx, agent.ID)
	if err != nil {
		return err
	}
	agent.Activity = activity
	agent.ElapsedSeconds = elapsed
	agent.ToolCount, agent.LastTool, err = e.Store.ToolActivity(ctx, agent.ID)
	if errors.Is(err, store.ErrNotFound) {
		agent.ToolCount = 0
		agent.LastTool = ""
		return nil
	}
	return err
}
