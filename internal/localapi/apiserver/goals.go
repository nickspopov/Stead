package apiserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) goalCommand(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	req := host.GoalRequest{RequestID: command.RequestID, Type: command.Type, ConversationID: command.ConversationID}
	if command.Type == localapi.CommandGoalEdit {
		var p localapi.GoalEditPayload
		if err := decodeStrict(payload, &p); err != nil {
			return localapi.Receipt{}, err
		}
		if p.Revision == "" {
			return localapi.Receipt{}, invalid("revision is required")
		}
		req.GoalID, req.Revision, req.Text = p.GoalID, p.Revision, p.Text
	} else {
		var p localapi.GoalPayload
		if err := decodeStrict(payload, &p); err != nil {
			return localapi.Receipt{}, err
		}
		req.GoalID = p.GoalID
	}
	if req.GoalID == "" {
		return localapi.Receipt{}, invalid("goal_id is required")
	}
	return receipt(s.Host.GoalCommand(ctx, req))
}

// goalError is a refused goal; reason tells a client what to do about it.
func goalError(err error, reason, goal string) error {
	e := apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	e.Body.Details = map[string]string{"reason": reason}
	if goal != "" {
		e.Body.Details["goal_id"] = goal
	}
	return e
}

// withListedGoals sets the goals of listed conversations. A goal that cannot
// be read is unknown in its own row and does not fail the list.
func (s *server) withListedGoals(ctx context.Context, list ...*localapi.Conversation) error {
	for _, c := range list {
		err := s.withGoals(ctx, c)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.GoalUnavailable = err != nil
		if s.newGoalError(c.ID, err) {
			fmt.Fprintf(os.Stderr, "local API: the goal of conversation %s cannot be read: %v\n", c.ID, err)
		}
	}
	return nil
}

// newGoalError reports whether err differs from the last read of this goal, so
// that a list, which is read often, logs a lasting error once.
func (s *server) newGoalError(id string, err error) bool {
	if err == nil {
		s.goalErrors.Delete(id)
		return false
	}
	last, _ := s.goalErrors.Swap(id, err.Error())
	return last != err.Error()
}

// withGoals sets the goals of conversations; an error fails the read, so a
// client keeps the snapshot it has.
func (s *server) withGoals(ctx context.Context, list ...*localapi.Conversation) error {
	for _, c := range list {
		if store.IsArchive(c.ID) {
			continue
		}
		view, err := s.Host.Goal(ctx, c.ID)
		if err != nil {
			return err
		}
		if view != nil {
			c.Goal = projectGoal(view)
		}
	}
	return nil
}

func projectGoal(v *engine.GoalView) *localapi.Goal {
	g := &localapi.Goal{ID: v.Goal.ID, Text: v.Goal.Objective, Revision: engine.GoalRevision(v.Goal.Objective), State: v.State, Reason: v.Reason, SetBy: v.SetBy,
		SetAt: v.Goal.CreatedAt, ReachedAt: v.Goal.CompletedAt, AsOf: time.Now().UTC(), Tokens: v.Goal.TokensUsed, TokensPartial: v.TokensPartial, TokenBudget: v.Goal.TokenBudget}
	if v.Known {
		elapsed, turns := v.Elapsed.Milliseconds(), v.Turns
		g.ElapsedMS, g.Turns = &elapsed, &turns
	}
	return g
}
