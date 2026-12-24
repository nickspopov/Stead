package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/tasks"
)

// ConversationModel reports the selection the next run of id will use.
func (e *Engine) ConversationModel(ctx context.Context, id string) (provider, model, thinking string, err error) {
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return "", "", "", err
	}
	return config.Provider, config.Model, config.Thinking, nil
}

// ConversationConfig is what the next run of id will use, from one read: its
// model and the native tools that go with it.
func (e *Engine) ConversationConfig(ctx context.Context, id string) (Config, error) {
	return e.modelConfig(ctx, id)
}

// SetConversationModel changes the selection read at the start of each run:
// the sessions catalog for managed roots, otherwise the model/<id> state.
// Model is a provider/model selector unless provider is given; an empty
// thinking keeps the conversation's current level. History is untouched:
// foreign provider metadata is already withheld from a different model.
func (e *Engine) SetConversationModel(ctx context.Context, id, provider, model, thinking string) error {
	if model == "" {
		return errors.New("model switch requires a model")
	}
	ids, err := e.Store.ListConversations(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(ids, id) {
		return errors.New("conversation not found")
	}
	current, err := e.modelConfig(ctx, id)
	if err != nil {
		return err
	}
	selected, err := e.resolveSelection(ctx, provider, model, thinking, current.Thinking)
	if err != nil {
		return err
	}

	if _, managed, err := e.RootSessionConfig(ctx, id); err != nil {
		return err
	} else if managed {
		if _, err = e.Sessions.SetSelection(ctx, id, selected); err != nil {
			return err
		}
		e.noteConversationModelChange(id)
		return nil
	}
	options := tasks.AgentOptions{Provider: selected.Provider, Model: selected.Model, Thinking: selected.Thinking}
	raw, err := e.Store.GetState(ctx, "model/"+id)
	if err != nil {
		return err
	}
	if len(raw) != 0 {
		var previous tasks.AgentOptions
		if err = json.Unmarshal(raw, &previous); err != nil {
			return err
		}
		options.WorkingDirectory = previous.WorkingDirectory
		options.Memory = previous.Memory
		options.CacheRetention = previous.CacheRetention
	}
	data, err := json.Marshal(options)
	if err != nil {
		return err
	}
	if err = e.Store.PutState(ctx, "model/"+id, data); err != nil {
		return err
	}
	e.noteConversationModelChange(id)
	return nil
}

func (e *Engine) noteConversationModelChange(id string) {
	e.mu.Lock()
	if s := e.sessions[id]; s != nil {
		s.selectionGen++
	}
	e.dropWarmLocked(id)
	e.mu.Unlock()
}

// ErrDefaultNotSaved: the new home default could not be saved; it was not applied.
var ErrDefaultNotSaved = errors.New("home default model not saved")

// resolveSelection resolves a model selector and validates it with thinking,
// where an empty thinking keeps currentThinking.
func (e *Engine) resolveSelection(ctx context.Context, provider, model, thinking, currentThinking string) (sessions.Selection, error) {
	var selected sessions.Selection
	if model == "" {
		return selected, errors.New("model switch requires a model")
	}
	selector := model
	if provider != "" {
		if strings.Contains(model, "/") {
			return selected, errors.New("choose provider plus bare model, or a provider/model selector")
		}
		selector = provider + "/" + model
	}
	if e.ResolveModel == nil || e.ValidateModel == nil {
		return selected, errors.New("model catalog unavailable")
	}
	var err error
	selected.Provider, selected.Model, err = e.ResolveModel(ctx, selector)
	if err != nil {
		return selected, err
	}
	selected.Thinking = thinking
	if thinking == "" {
		selected.Thinking = currentThinking
	}
	return selected, e.ValidateModel(ctx, selected.Provider, selected.Model, selected.Thinking)
}

// runDefaultKey carries the home default a run started with, so context
// building, compaction and runtime.info stay on the run's model after a live
// SetDefaultModel; the next run reads the new default.
type runDefaultKey struct{}

type runDefault struct{ id, provider, model, thinking string }

func (e *Engine) pinDefault(ctx context.Context, id string) context.Context {
	p, m, t := e.DefaultModel()
	return context.WithValue(ctx, runDefaultKey{}, runDefault{id, p, m, t})
}

// defaultConfig copies Config under defaultMu: SetDefaultModel changes the
// home default while runs read it.
func (e *Engine) defaultConfig() Config {
	e.defaultMu.RLock()
	defer e.defaultMu.RUnlock()
	return e.Config
}

// runConfig is defaultConfig with the selection pinned for the run of id, if any.
func (e *Engine) runConfig(ctx context.Context, id string) Config {
	config := e.defaultConfig()
	if pinned, ok := ctx.Value(runDefaultKey{}).(runDefault); ok && pinned.id == id {
		config.Provider, config.Model, config.Thinking = pinned.provider, pinned.model, pinned.thinking
	}
	return config
}

// DefaultModel is the home default selection.
func (e *Engine) DefaultModel() (provider, model, thinking string) {
	c := e.defaultConfig()
	return c.Provider, c.Model, c.Thinking
}

// SetDefaultModel changes the home default from the next run of every
// conversation without its own selection, and of conversations created later.
// PersistDefault, when set, saves it first; an empty thinking keeps the level.
func (e *Engine) SetDefaultModel(ctx context.Context, provider, model, thinking string) error {
	_, _, currentThinking := e.DefaultModel()
	selected, err := e.resolveSelection(ctx, provider, model, thinking, currentThinking)
	if err != nil {
		return err
	}
	e.defaultMu.Lock()
	if e.PersistDefault != nil {
		if err = e.PersistDefault(selected.Provider, selected.Model, selected.Thinking); err != nil {
			e.defaultMu.Unlock()
			return fmt.Errorf("%w: %v", ErrDefaultNotSaved, err)
		}
	}
	changed := e.Config.Provider != selected.Provider || e.Config.Model != selected.Model || e.Config.Thinking != selected.Thinking
	e.Config.Provider, e.Config.Model, e.Config.Thinking = selected.Provider, selected.Model, selected.Thinking
	e.defaultMu.Unlock()

	if changed {
		e.mu.Lock()
		e.defaultSelectionGen++
		if w := e.warm; w != nil && w.inherited {
			e.dropWarmLocked(w.req.Conversation)
		}
		e.mu.Unlock()
	}
	return nil
}
