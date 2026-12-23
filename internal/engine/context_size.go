package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

// Sizes of SetContextSize.
const (
	ContextStandard = "standard"
	ContextMaximum  = "maximum"
)

// contextSizesAge is how old the published sizes may be when the owner looks
// at the choice.
const contextSizesAge = time.Hour

// ErrContextSize: the model does not offer the requested size.
var ErrContextSize = errors.New("context size not available")

// ContextChoices lists the models with their context sizes for this agent. It
// first asks the provider for its sizes when the known ones are
// old; without an answer the known ones stand.
func (e *Engine) ContextChoices(ctx context.Context) []provider.ContextChoice {
	_ = e.ContextSizes.Refresh(ctx, contextSizesAge)
	return e.ContextSizes.Choices(e.standardCatalog())
}

// SetContextSize chooses the standard or the maximum size of a model for every
// conversation of this agent, from its next run, and returns the
// choices after it. PersistContextSize saves it first.
func (e *Engine) SetContextSize(ctx context.Context, providerName, model, size string) ([]provider.ContextChoice, error) {
	key := providerName + "/" + model
	if e.ContextSizes == nil || e.PersistContextSize == nil {
		return nil, ErrUnavailable
	}
	if size != ContextStandard && size != ContextMaximum {
		return nil, fmt.Errorf("%w: choose %s or %s", ErrContextSize, ContextStandard, ContextMaximum)
	}
	maximum := 0
	if size == ContextMaximum {
		for _, c := range e.ContextChoices(ctx) {
			if c.Provider == providerName && c.Model == model {
				maximum = c.Maximum
			}
		}
		if maximum == 0 {
			return nil, fmt.Errorf("%w: no larger size of %s is known; it needs a sign-in to the provider and a connection", ErrContextSize, key)
		}
	}
	// defaultMu orders the writes of config.json (SetDefaultModel).
	e.defaultMu.Lock()
	defer e.defaultMu.Unlock()
	if err := e.ContextSizes.Choose(providerName, model, maximum, func() error { return e.PersistContextSize(key, maximum) }); err != nil {
		return nil, err
	}
	return e.ContextSizes.Choices(e.standardCatalog()), nil
}
