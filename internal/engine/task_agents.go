package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type taskMessage struct {
	ID        int64  `json:"id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	ToolName  string `json:"tool_name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Truncated bool   `json:"truncated"`
}

func boundedTaskText(text string, limit int) (string, bool) {
	chars := []rune(text)
	if len(chars) <= limit {
		return text, false
	}
	return string(chars[:limit]), true
}

func (e *Engine) taskRecentMessages(ctx context.Context, viewer, target string, limit, maxChars int) ([]taskMessage, error) {
	if err := e.Tasks.CanObserve(ctx, viewer, target); err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = 8
	}
	if maxChars == 0 {
		maxChars = 800
	}
	if limit < 1 || limit > 50 || maxChars < 80 || maxChars > 2000 {
		return nil, errors.New("agents.recent_messages: limit must be 1..50 and max_chars 80..2000")
	}
	messages, err := e.Store.RecentMessages(ctx, target, limit)
	if err != nil {
		return nil, err
	}
	out := make([]taskMessage, 0, len(messages))
	for _, m := range messages {
		text, cut := boundedTaskText(m.Text, maxChars)
		// Bound the complete item, not each potentially large field separately.
		remaining := maxChars - len([]rune(text))
		arguments, argsCut := boundedTaskText(m.Arguments, remaining)
		out = append(out, taskMessage{ID: m.ID, Role: m.Role, Text: text, ToolName: m.ToolName, Arguments: arguments, Truncated: cut || argsCut})
	}
	return out, nil
}

// modelConfig returns a per-request copy. Concurrent children never mutate the
// engine's default Config, and the KV entry remains authoritative after restart.
func (e *Engine) modelConfig(ctx context.Context, id string) (Config, error) {
	config, _, err := e.modelConfigWithSource(ctx, id)
	return config, err
}

// modelConfigWithSource returns the effective config for id and whether its
// model selection inherited the home default rather than an explicit override.
func (e *Engine) modelConfigWithSource(ctx context.Context, id string) (Config, bool, error) {
	if e.Tasks != nil {
		if err := e.Tasks.RequireActive(ctx, id); err != nil {
			return Config{}, false, err
		}
	}
	config, inherited, err := e.selectionWithSource(ctx, id)
	if err != nil {
		return Config{}, false, err
	}
	override, err := e.cacheRetentionOverride(ctx, id)
	if override != "" {
		config.CacheRetention = override
	}
	config.ContextWindow = e.ContextSizes.Window(config.Provider, config.Model)
	if err == nil && config.Provider == provider.ClaudeCLIProvider {
		config.NativeTools, err = e.loadNativeTools(ctx, id)
	}
	return config, inherited, err
}

// selection is the model selection of id, without session admission.
func (e *Engine) selection(ctx context.Context, id string) (Config, error) {
	config, _, err := e.selectionWithSource(ctx, id)
	return config, err
}

func (e *Engine) selectionWithSource(ctx context.Context, id string) (Config, bool, error) {
	config := e.runConfig(ctx, id)
	if config.CacheRetention == "" {
		config.CacheRetention = "long"
	}
	metadata, managed, err := e.RootSessionConfig(ctx, id)
	if err != nil {
		return Config{}, false, err
	}
	if managed {
		config.Provider = metadata.Provider
		config.Model = metadata.Model
		config.Thinking = metadata.Thinking
		config.WorkingDirectory = metadata.CWD
		return config, false, nil
	}
	raw, err := e.Store.GetState(ctx, "model/"+id)
	if err != nil {
		return Config{}, false, err
	}
	if len(raw) == 0 {
		return config, true, nil
	}
	var options tasks.AgentOptions
	if err = json.Unmarshal(raw, &options); err != nil {
		return Config{}, false, err
	}
	if options.Provider == "" || options.Model == "" {
		return Config{}, false, errors.New("agent model configuration is incomplete")
	}
	config.Provider = options.Provider
	config.Model = options.Model
	config.Thinking = options.Thinking
	if options.CacheRetention != "" {
		config.CacheRetention = options.CacheRetention
	}
	if options.WorkingDirectory != "" {
		config.WorkingDirectory = options.WorkingDirectory
	}
	return config, false, nil
}

// memoryNone reports whether a child conversation was spawned with memory "none".
func (e *Engine) memoryNone(ctx context.Context, id string) (bool, error) {
	if e.Tasks == nil {
		return false, nil // children exist only with a task service
	}
	raw, err := e.Store.GetState(ctx, "model/"+id)
	if err != nil || len(raw) == 0 {
		return false, err
	}
	var options tasks.AgentOptions
	if err = json.Unmarshal(raw, &options); err != nil {
		return false, err
	}
	return options.Memory == "none", nil
}

func (e *Engine) StartAgentConversation(ctx context.Context, parentID string, options tasks.AgentOptions) (string, tasks.AgentOptions, error) {
	config, err := e.modelConfig(ctx, parentID)
	if err != nil {
		return "", tasks.AgentOptions{}, err
	}
	if options.Model != "" || options.Provider != "" {
		if options.Model == "" {
			return "", tasks.AgentOptions{}, errors.New("agents.spawn: provider requires model")
		}
		selector := options.Model
		if options.Provider != "" {
			if strings.Contains(selector, "/") {
				return "", tasks.AgentOptions{}, errors.New("agents.spawn: choose provider plus bare model, or model provider/model selector")
			}
			selector = options.Provider + "/" + selector
		}
		if e.ResolveModel == nil {
			return "", tasks.AgentOptions{}, errors.New("agent model catalog unavailable")
		}
		config.Provider, config.Model, err = e.ResolveModel(ctx, selector)
		if err != nil {
			return "", tasks.AgentOptions{}, err
		}
		if config.Provider == "" || config.Model == "" {
			return "", tasks.AgentOptions{}, errors.New("agent model catalog returned incomplete selection")
		}
	}
	if options.Thinking != "" {
		config.Thinking = options.Thinking
	}
	if options.WorkingDirectory != "" {
		if config.WorkingDirectory, err = childDirectory(options.WorkingDirectory); err != nil {
			return "", tasks.AgentOptions{}, err
		}
	}
	if options.CacheRetention != "" {
		if !ValidCacheRetention(options.CacheRetention) {
			return "", tasks.AgentOptions{}, errors.New("agents.spawn: cache retention must be none, short or long")
		}
		config.CacheRetention = options.CacheRetention
	}
	if len(options.NativeTools) > 0 {
		if err = checkNativeTools(config, options.NativeTools); err != nil {
			return "", tasks.AgentOptions{}, fmt.Errorf("agents.spawn: %w", err)
		}
	}
	parentNone, err := e.memoryNone(ctx, parentID)
	if err != nil {
		return "", tasks.AgentOptions{}, err
	}
	switch options.Memory {
	case "":
		options.Memory = "full"
		if parentNone {
			options.Memory = "none"
		}
	case "full":
		if parentNone {
			return "", tasks.AgentOptions{}, errors.New("agents.spawn: a memory none agent cannot spawn a memory full child")
		}
	case "none":
	default:
		return "", tasks.AgentOptions{}, errors.New("agents.spawn: memory must be full or none")
	}
	if e.ValidateModel == nil {
		return "", tasks.AgentOptions{}, errors.New("agent model validation unavailable")
	}
	if err = e.ValidateModel(ctx, config.Provider, config.Model, config.Thinking); err != nil {
		return "", tasks.AgentOptions{}, err
	}
	resolved := tasks.AgentOptions{Provider: config.Provider, Model: config.Model, Thinking: config.Thinking, WorkingDirectory: config.WorkingDirectory, Memory: options.Memory, CacheRetention: config.CacheRetention}
	data, err := json.Marshal(resolved)
	if err != nil {
		return "", tasks.AgentOptions{}, err
	}
	conversation := options.ID
	if conversation == "" {
		if conversation, err = store.NewID(); err != nil {
			return "", tasks.AgentOptions{}, err
		}
	}
	if err = e.Store.CreateConversationWithState(ctx, conversation, "model/"+conversation, data, false); err != nil {
		return "", tasks.AgentOptions{}, err
	}
	if len(options.NativeTools) > 0 {
		if err = e.putNativeTools(ctx, conversation, config, options.NativeTools, nil); err != nil {
			return "", tasks.AgentOptions{}, errors.Join(err, e.Store.DiscardConversation(context.WithoutCancel(ctx), conversation))
		}
	}
	return conversation, resolved, nil
}

// DiscardAgentConversation is tasks.AgentEngine. The conversation was listed
// as a root until its child was refused; if it was written to, it stays.
func (e *Engine) DiscardAgentConversation(ctx context.Context, id string) error {
	return e.Store.DiscardConversation(ctx, id)
}
