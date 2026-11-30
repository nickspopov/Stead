package harness

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

// GoalCreate is an explicit API action, never a side effect of a task.
// userRequested must reflect an actual owner request checked by the host.
func (v *View) GoalCreate(ctx context.Context, objective string, tokenBudget int64, userRequested bool) (*Goal, error) {
	if v.global {
		return nil, errors.New("harness: goals are session-local")
	}
	if !userRequested {
		return nil, errors.New("harness: goals require an explicit owner request")
	}
	if strings.TrimSpace(objective) == "" || !validText(objective, MaxEntryChars) || tokenBudget < 0 {
		return nil, errors.New("harness: invalid goal objective or budget")
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	o, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if o.Goal != nil && o.Goal.Status == "active" {
		return nil, ErrConflict
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	o.Goal = &Goal{ID: id, Objective: objective, TokenBudget: tokenBudget, Status: "active", CreatedAt: time.Now().UTC()}
	if err = v.writeEntries(ctx, o, revision); err != nil {
		return nil, err
	}
	return o.Goal, nil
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
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if d.Goal == nil {
		return nil, ErrNotFound
	}
	if d.Goal.Status != "active" {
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
