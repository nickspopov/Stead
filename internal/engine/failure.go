package engine

import (
	"context"
	"errors"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// RunFailure is the error of a failed run. It keeps the wrapped error's text
// and chain and adds only a store Failure label, never error, user or upstream text.
type RunFailure struct {
	label string
	err   error
}

func (f *RunFailure) Error() string { return f.err.Error() }
func (f *RunFailure) Unwrap() error { return f.err }

// RunFailure returns the store Failure label.
func (f *RunFailure) RunFailure() string { return f.label }

// newRunFailure labels err with the label of the phase that failed; an expired
// deadline is a host timeout and an unlabelled phase is host work.
func newRunFailure(ctx context.Context, label string, err error) *RunFailure {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		label = store.FailureHostTimeout
	case errors.Is(err, provider.ErrFirstOutputTimeout):
		label = store.FailureModelTimeout
	case label == store.FailureModelProvider && provider.IsRefusal(err):
		label = store.FailureModelRefusal
	case label == store.FailureModelProvider && provider.SignInFailure(err):
		label = store.FailureModelSignIn
	case label == store.FailureModelProvider && provider.LimitFailure(err):
		label = store.FailureModelLimit
	case errors.Is(err, store.ErrOwnerInstructionsUnreadable):
		label = store.FailureHostInstructions
	case label == "":
		label = store.FailureHostInternal
	}
	return &RunFailure{label: label, err: err}
}

// contextFailure labels a context manager error by its structured type and
// gives any other error label.
func contextFailure(err error, label string) string {
	var rejected *contextmanager.CompactionError
	var summary *contextmanager.SummaryFailure
	switch {
	case errors.As(err, &rejected), errors.As(err, &summary):
		return store.FailureContextSummary
	case errors.Is(err, contextmanager.ErrMedia):
		return store.FailureContextMedia
	case errors.Is(err, contextmanager.ErrCompactionStopped), errors.Is(err, contextmanager.ErrBudget):
		return store.FailureContextCompaction
	}
	return label
}

// FailureNote is tasks.FailureNoteEngine.
func (e *Engine) FailureNote(ctx context.Context, inputKey string) (string, error) {
	return e.Store.FailureNote(ctx, inputKey)
}
