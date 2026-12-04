package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
	if agent.Status == "waiting" {
		if agent.WaitingOn, err = e.waitingOn(ctx, agent.ID); err != nil {
			return err
		}
	}
	agent.ToolCount, agent.LastTool, err = e.Store.ToolActivity(ctx, agent.ID)
	if errors.Is(err, store.ErrNotFound) {
		agent.ToolCount = 0
		agent.LastTool = ""
		return nil
	}
	return err
}

// waitingOn lists what a waiting child waits on: its running ordinary
// commands, shortened, with their elapsed time, and its unfinished children.
func (e *Engine) waitingOn(ctx context.Context, id string) ([]string, error) {
	var out []string
	if e.Processes != nil {
		handles, err := e.Processes.List(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, h := range handles {
			if h.Running && !h.Persistent {
				out = append(out, fmt.Sprintf("command %q running %s", shortCommand(h.Command), time.Since(h.CreatedAt).Round(time.Second)))
			}
		}
	}
	children, err := e.Tasks.Collect(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, child := range children {
		if child.Status == "pending" || child.Status == "running" || child.Status == "waiting" {
			out = append(out, fmt.Sprintf("child %q %s", child.Name, child.Status))
		}
	}
	return out, nil
}

func shortCommand(command string) string {
	line, _, more := strings.Cut(strings.TrimSpace(command), "\n")
	if runes := []rune(line); len(runes) > 80 {
		line, more = string(runes[:80]), true
	}
	if more {
		line += " …"
	}
	return line
}
