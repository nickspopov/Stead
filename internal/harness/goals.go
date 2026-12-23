package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// GoalSpec is a goal to be set. Replaces names the active goal it takes the
// place of; without it an active goal is a conflict.
type GoalSpec struct {
	Objective   string
	TokenBudget int64
	Replaces    string
}

// GoalCreate is an explicit API action, never a side effect of a task.
// userRequested must reflect an actual owner request checked by the host.
func (v *View) GoalCreate(ctx context.Context, objective string, tokenBudget int64, userRequested bool) (*Goal, error) {
	if !userRequested {
		return nil, errors.New("harness: goals require an explicit owner request")
	}
	return v.GoalStart(ctx, GoalSpec{Objective: objective, TokenBudget: tokenBudget}, func(goal *Goal, key string, document json.RawMessage) error {
		return v.service.store.PutState(ctx, key, document)
	})
}

// GoalStart sets a goal with a commit of the caller, who writes the document
// under its key together with what must not exist without the goal. An error of
// commit means that no goal was set.
func (v *View) GoalStart(ctx context.Context, spec GoalSpec, commit func(goal *Goal, key string, document json.RawMessage) error) (*Goal, error) {
	if v.global {
		return nil, errors.New("harness: goals are session-local")
	}
	if err := ValidObjective(spec.Objective); err != nil {
		return nil, err
	}
	if spec.TokenBudget < 0 {
		return nil, errors.New("harness: invalid goal budget")
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	o, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if o.Goal != nil && o.Goal.Status == "active" && o.Goal.ID != spec.Replaces {
		return nil, ErrConflict
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	o.Goal = &Goal{ID: id, Objective: spec.Objective, TokenBudget: spec.TokenBudget, Status: "active", CreatedAt: time.Now().UTC()}
	document, err := v.encodeEntries(ctx, o, revision)
	if err != nil {
		return nil, err
	}
	if err = commit(o.Goal, v.key, document); err != nil {
		return nil, err
	}
	return o.Goal, nil
}

// ErrObjective is an objective that cannot be a goal.
var ErrObjective = errors.New("invalid goal")

// ValidObjective says why text cannot be the objective of a goal.
func ValidObjective(text string) error {
	switch n := utf8.RuneCountInString(text); {
	case strings.TrimSpace(text) == "":
		return fmt.Errorf("%w: the text is empty", ErrObjective)
	case n > MaxEntryChars:
		return fmt.Errorf("%w: a goal can have at most %d characters, this one has %d; keep the details in a file and name it in the goal", ErrObjective, MaxEntryChars, n)
	case !validText(text, MaxEntryChars):
		return fmt.Errorf("%w: the text is not valid UTF-8", ErrObjective)
	}
	return nil
}

// GoalEdit changes the objective of the active goal id and nothing else: its
// ID, counters and budget stay. from is the objective the editor started from;
// ErrConflict when that is no longer the goal's.
func (v *View) GoalEdit(ctx context.Context, id string, from func(objective string) bool, objective string) (*Goal, error) {
	if err := ValidObjective(objective); err != nil {
		return nil, err
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if d.Goal == nil || d.Goal.ID != id || d.Goal.Status != "active" || !from(d.Goal.Objective) {
		return nil, ErrConflict
	}
	d.Goal.Objective = objective
	if err = v.writeEntries(ctx, d, revision); err != nil {
		return nil, err
	}
	return d.Goal, nil
}
func (v *View) GoalGet(ctx context.Context) (*Goal, error) {
	if v.global {
		return nil, errors.New("harness: goals are session-local")
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	o, _, err := v.readEntries(ctx)
	return o.Goal, err
}

// GoalAccount records actual usage supplied by the host; a budget is informational,
// not an invented token estimate or permission to keep working indefinitely.
func (v *View) GoalAccount(ctx context.Context, tokens, turns int64) (*Goal, error) {
	if v.global || tokens < 0 || turns < 0 {
		return nil, errors.New("harness: invalid goal accounting")
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	o, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if o.Goal == nil {
		return nil, ErrNotFound
	}
	if o.Goal.Status != "active" {
		return nil, ErrConflict
	}
	if tokens > math.MaxInt64-o.Goal.TokensUsed || turns > math.MaxInt64-o.Goal.Turns {
		return nil, errors.New("harness: usage overflow")
	}
	o.Goal.TokensUsed += tokens
	o.Goal.Turns += turns
	if err = v.writeEntries(ctx, o, revision); err != nil {
		return nil, err
	}
	return o.Goal, nil
}
func (v *View) GoalComplete(ctx context.Context, achieved bool) (*Goal, error) {
	if v.global || !achieved {
		return nil, errors.New("harness: completion requires an achieved session goal")
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	o, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if o.Goal == nil {
		return nil, ErrNotFound
	}
	if o.Goal.Status != "active" {
		return nil, ErrConflict
	}
	now := time.Now().UTC()
	o.Goal.Status = "completed"
	o.Goal.CompletedAt = &now
	if err = v.writeEntries(ctx, o, revision); err != nil {
		return nil, err
	}
	return o.Goal, nil
}

// GoalClear cancels a goal on an explicit owner request without claiming it was
// achieved. The terminal objective and actual counters remain available as audit.
func (v *View) GoalClear(ctx context.Context, userRequested bool) (*Goal, error) {
	if v.global || !userRequested {
		return nil, errors.New("harness: clearing a session goal requires an explicit owner request")
	}
	return v.goalCancel(ctx, "")
}

// GoalCancel is GoalClear for the goal id only; ErrConflict when it is not the
// active one.
func (v *View) GoalCancel(ctx context.Context, id string) (*Goal, error) {
	if id == "" {
		return nil, ErrConflict
	}
	return v.goalCancel(ctx, id)
}

func (v *View) goalCancel(ctx context.Context, id string) (*Goal, error) {
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if d.Goal == nil {
		return nil, ErrNotFound
	}
	if d.Goal.Status != "active" || id != "" && d.Goal.ID != id {
		return nil, ErrConflict
	}
	now := time.Now().UTC()
	d.Goal.Status = "cancelled"
	d.Goal.CancelledAt = &now
	if err = v.writeEntries(ctx, d, revision); err != nil {
		return nil, err
	}
	return d.Goal, nil
}
