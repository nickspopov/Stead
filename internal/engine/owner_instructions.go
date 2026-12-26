package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/store"
)

const ownerInstructionsHeading = "# Instructions from the owner"

// OwnerInstructions returns the stored owner instructions for this home.
func (e *Engine) OwnerInstructions(ctx context.Context) (store.OwnerInstructions, error) {
	if e.Store == nil {
		return store.OwnerInstructions{}, nil
	}
	return e.Store.OwnerInstructions(ctx)
}

// SetOwnerInstructions saves the owner instructions for this home when the
// stored revision matches expectedRevision.
func (e *Engine) SetOwnerInstructions(ctx context.Context, expectedRevision int64, text string) (store.OwnerInstructions, error) {
	if e.Store == nil {
		return store.OwnerInstructions{}, ErrUnavailable
	}
	return e.Store.SetOwnerInstructions(ctx, expectedRevision, text)
}

// ReplaceDamagedOwnerInstructions replaces a damaged owner/instructions record.
func (e *Engine) ReplaceDamagedOwnerInstructions(ctx context.Context, text string) (store.OwnerInstructions, error) {
	if e.Store == nil {
		return store.OwnerInstructions{}, ErrUnavailable
	}
	return e.Store.ReplaceDamagedOwnerInstructions(ctx, text)
}

func (e *Engine) ownerInstructionsSection(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	inst, err := e.OwnerInstructions(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", err
	}
	if inst.Text == "" {
		return "", nil
	}
	return "\n\n" + ownerInstructionsHeading + "\n" + inst.Text, nil
}
