package engine

import (
	"context"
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

// ContextChoices lists the models with their context sizes for this agent, at
// once. With refresh it first asks the provider for its sizes when the known
// ones are old; without an answer the known ones stand.
func (e *Engine) ContextChoices(ctx context.Context, refresh bool) []provider.ContextChoice {
	if refresh {
		_ = e.ContextSizes.Refresh(ctx, contextSizesAge)
	}
	return e.ContextSizes.Choices()
}

// SetContextSize chooses the standard or the maximum size of a model for every
// conversation of this agent, from its next run, and returns the choices after
// it. PersistContextSize saves it first.
func (e *Engine) SetContextSize(providerName, model, size string) ([]provider.ContextChoice, error) {
	if e.ContextSizes == nil || e.PersistContextSize == nil {
		return nil, ErrUnavailable
	}
	if size != ContextStandard && size != ContextMaximum {
		return nil, fmt.Errorf("%w: choose %s or %s", provider.ErrContextSize, ContextStandard, ContextMaximum)
	}
	// defaultMu orders the writes of config.json (SetDefaultModel).
	e.defaultMu.Lock()
	defer e.defaultMu.Unlock()
	save := func(maximum int) error { return e.PersistContextSize(providerName+"/"+model, maximum) }
	if err := e.ContextSizes.Choose(providerName, model, size == ContextMaximum, save); err != nil {
		return nil, err
	}
	return e.ContextSizes.Choices(), nil
}
