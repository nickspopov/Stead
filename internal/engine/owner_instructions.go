package engine

import (
	"context"
)

const ownerInstructionsHeading = "# Instructions from the owner"

type ownerInstructionsPinKey struct{}

// withPinnedOwnerInstructions pins the rendered owner section (including "")
// on ctx so context.inspect inside a run uses the same text as the run.
func withPinnedOwnerInstructions(ctx context.Context, section string) context.Context {
	return context.WithValue(ctx, ownerInstructionsPinKey{}, section)
}

// carryOwnerInstructions passes the run's pinned owner section to kernel capability calls.
func carryOwnerInstructions(dst, run context.Context) context.Context {
	if pinned, ok := run.Value(ownerInstructionsPinKey{}).(string); ok {
		return context.WithValue(dst, ownerInstructionsPinKey{}, pinned)
	}
	return dst
}

// OwnerInstructions returns the stored owner instructions text for this home.
func (e *Engine) OwnerInstructions(ctx context.Context) (string, error) {
	if e.Store == nil {
		return "", nil
	}
	return e.Store.OwnerInstructions(ctx)
}

// SetOwnerInstructions saves owner instructions when the stored text matches base
// (or when base is nil and the stored record is damaged).
func (e *Engine) SetOwnerInstructions(ctx context.Context, base *string, text string) (string, error) {
	return e.Store.SetOwnerInstructions(ctx, base, text)
}

func (e *Engine) ownerInstructionsSection(ctx context.Context) (section string, pinned bool, err error) {
	if s, ok := ctx.Value(ownerInstructionsPinKey{}).(string); ok {
		return s, true, nil
	}
	if err = ctx.Err(); err != nil {
		return "", false, err
	}
	text, err := e.OwnerInstructions(ctx)
	if err != nil || text == "" {
		return "", false, err
	}
	return "\n\n" + ownerInstructionsHeading + "\n" + text, false, nil
}
