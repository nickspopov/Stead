package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/tasks"
)

// applyRole resolves a subagent harness entry, session scope before global, and
// fills unset spawn options from it. Its content precedes the task in the child's
// first durable message, so it survives restarts like any spawn prompt.
func (e *Engine) applyRole(ctx context.Context, conversation, role, prompt string, options tasks.AgentOptions) (string, tasks.AgentOptions, error) {
	if e.Harness == nil {
		return "", options, errors.New("agents.spawn: harness unavailable for role")
	}
	if prompt == "" {
		return "", options, errors.New("agents.spawn: prompt required with role")
	}
	var entry harness.Entry
	var err error
	for _, global := range []bool{false, true} {
		var view *harness.View
		if view, err = e.Harness.View(conversation, global); err != nil {
			return "", options, err
		}
		if entry, err = view.Get(ctx, role); !errors.Is(err, harness.ErrNotFound) {
			break
		}
	}
	if errors.Is(err, harness.ErrNotFound) {
		return "", options, fmt.Errorf("agents.spawn: role %q not found in session or global harness entries", role)
	}
	if err != nil {
		return "", options, err
	}
	if entry.Kind != harness.Subagent {
		return "", options, fmt.Errorf("agents.spawn: harness entry %q is kind %s, not subagent", role, entry.Kind)
	}
	if options.Model == "" && options.Provider == "" {
		options.Model = entry.Model
	}
	if options.Thinking == "" {
		options.Thinking = entry.Thinking
	}
	if options.WorkingDirectory == "" {
		options.WorkingDirectory = entry.CWD
	}
	if options.Memory == "" {
		options.Memory = entry.Memory
	}
	if options.CacheRetention == "" {
		options.CacheRetention = entry.CacheRetention
	}
	brief := fmt.Sprintf("Role %q (%s, v%d):\n%s\n\nTask:\n%s", entry.ID, entry.Title, entry.Version, entry.Content, prompt)
	return brief, options, nil
}

func childDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("agents.spawn: cwd must be absolute")
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("agents.spawn: cwd: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("agents.spawn: cwd: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("agents.spawn: cwd is not a directory")
	}
	return path, nil
}
