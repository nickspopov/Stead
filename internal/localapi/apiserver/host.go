package apiserver

import (
	"context"
	"errors"
	"github.com/nickspopov/stead/internal/localapi"
	"net/http"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// hostError maps host facade errors to contract error codes (contract §9).
func hostError(err error) error {
	var stale *host.StaleRunError
	var exists *host.ResidentExistsError
	var goal *engine.ErrGoalActive
	switch {
	case err == nil:
		return nil
	case errors.As(err, &stale):
		e := apiError(http.StatusConflict, localapi.CodeStaleTarget, "expected run is not the running run")
		e.Body.Details = map[string]string{"expected_run_id": stale.ExpectedRunID, "current_run_id": stale.CurrentRunID, "current_status": stale.CurrentStatus}
		return e
	case errors.As(err, &exists):
		e := apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
		e.Body.Details = map[string]string{"reason": localapi.ReasonResidentExists, "resident_id": exists.ID}
		return e
	case errors.As(err, &goal):
		return goalError(err, localapi.ReasonGoalActive, goal.GoalID)
	case errors.Is(err, engine.ErrGoalQueued):
		return goalError(err, localapi.ReasonGoalQueued, "")
	case errors.Is(err, engine.ErrGoalChanged):
		return goalError(err, localapi.ReasonGoalChanged, "")
	case errors.Is(err, engine.ErrGoalBudget):
		return goalError(errors.New("the token budget of this goal is used up, or its use is unknown"), localapi.ReasonGoalBudget, "")
	case errors.Is(err, harness.ErrObjective), errors.Is(err, harness.ErrFull):
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, err.Error())
	case errors.Is(err, host.ErrInvalidReplyTo):
		e := apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, err.Error())
		e.Body.Details = map[string]string{"reason": localapi.ReasonInvalidReplyTo}
		return e
	case errors.Is(err, host.ErrSignIn):
		e := apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, err.Error())
		e.Body.Details = map[string]string{"reason": localapi.ReasonSignIn}
		return e
	case errors.Is(err, host.ErrInvalid):
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, err.Error())
	case errors.Is(err, host.ErrReadOnly), errors.Is(err, engine.ErrResidentOff), errors.Is(err, store.ErrResidentNotOn), errors.Is(err, sessions.ErrResident), errors.Is(err, tasks.ErrFenced):
		return apiError(http.StatusForbidden, localapi.CodeReadOnly, err.Error())
	case errors.Is(err, host.ErrNotFound):
		return apiError(http.StatusNotFound, localapi.CodeNotFound, err.Error())
	case errors.Is(err, host.ErrConflict):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	case errors.Is(err, host.ErrUnsupported):
		return apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, err.Error())
	case errors.Is(err, engine.ErrDefaultNotSaved):
		return apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, err.Error())
	case errors.Is(err, host.ErrChanging):
		e := apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, err.Error())
		e.Body.Details = map[string]string{"reason": "changing"}
		return e
	case errors.Is(err, host.ErrUnknown):
		// The command may have committed: the client resolves it by request ID.
		e := apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, err.Error())
		e.Body.Details = map[string]string{"outcome": "unknown"}
		return e
	}
	return err
}

func receipt(r host.Receipt, err error) (localapi.Receipt, error) {
	if err != nil {
		return localapi.Receipt{}, hostError(err)
	}
	if r.Status == host.ReceiptRejected {
		// Nothing was admitted; the same request ID may be retried.
		e := apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, "command rejected: "+r.Detail)
		e.Body.Retryable = true
		e.Body.Details = map[string]string{"receipt_status": host.ReceiptRejected}
		return localapi.Receipt{}, e
	}
	return convertReceipt(r), nil
}

func (s *server) origin(ctx context.Context, conversation string) (string, error) {
	origin, err := s.Host.Origin(ctx, conversation)
	if err == nil && store.IsArchive(conversation) {
		origin = localapi.OriginArchive
	}
	return origin, hostError(err)
}

func (s *server) create(ctx context.Context, requestID string, p localapi.CreateConversationPayload) (localapi.Receipt, error) {
	return receipt(s.Host.CreateLocalConversation(ctx, host.CreateRequest{RequestID: requestID, Name: p.Name, CWD: p.CWD, Provider: p.Provider, Model: p.Model, Thinking: p.Thinking, Background: p.Background, NativeTools: p.NativeTools}))
}

func (s *server) createResident(ctx context.Context, requestID string, p localapi.ResidentCreatePayload, settings store.ResidentSettings) (localapi.Receipt, error) {
	return receipt(s.Host.CreateResident(ctx, host.ResidentCreateRequest{RequestID: requestID, Name: p.Name, Provider: p.Provider, Model: p.Model, Thinking: p.Thinking, Settings: settings}))
}

func (s *server) submit(ctx context.Context, requestID, conversation string, p localapi.InputPayload) (localapi.Receipt, error) {
	req := host.InputRequest{RequestID: requestID, ConversationID: conversation, Text: p.Text, Mode: p.Mode, AttachmentIDs: p.AttachmentIDs, ResidentEpoch: p.ResidentEpoch, ReplyTo: p.ReplyTo}
	if p.Voice != nil {
		req.Voice, req.VoiceContext = true, p.Voice.Context
	}
	if p.Goal != nil {
		req.Goal, req.GoalReplaces = true, p.Goal.Replaces
	}
	return receipt(s.Host.SendInput(ctx, req))
}

func (s *server) deliver(ctx context.Context, requestID, conversation string, p localapi.ChannelPayload) (localapi.Receipt, error) {
	return receipt(s.Host.SendChannel(ctx, host.ChannelRequest{RequestID: requestID, ConversationID: conversation, Channel: p.Channel, ID: p.ID, Sender: p.Sender, Trust: p.Trust, Text: p.Text}))
}

func (s *server) stop(ctx context.Context, requestID, conversation string, p localapi.StopPayload) (localapi.Receipt, error) {
	return receipt(s.Host.Stop(ctx, host.StopRequest{RequestID: requestID, ConversationID: conversation, ExpectedRunID: p.ExpectedRunID, Subtree: p.Scope == localapi.StopScopeSubtree}))
}

func (s *server) setModel(ctx context.Context, requestID, conversation string, p localapi.ModelSetPayload) (localapi.Receipt, error) {
	return receipt(s.Host.SetModel(ctx, host.ModelRequest{RequestID: requestID, ConversationID: conversation, Provider: p.Provider, Model: p.Model, Thinking: p.Thinking}))
}

func (s *server) setNativeTool(ctx context.Context, requestID, conversation string, p localapi.NativeToolPayload) (localapi.Receipt, error) {
	return receipt(s.Host.SetNativeTool(ctx, host.NativeToolRequest{RequestID: requestID, ConversationID: conversation, Tool: p.Tool, On: *p.On}))
}

// lookupReceipt returns every recorded state, including pending and rejected.
func (s *server) lookupReceipt(ctx context.Context, requestID string) (localapi.Receipt, error) {
	r, err := s.Host.Receipt(ctx, requestID)
	if err != nil {
		return localapi.Receipt{}, hostError(err)
	}
	return convertReceipt(r), nil
}

func convertReceipt(r host.Receipt) localapi.Receipt {
	return localapi.Receipt{RequestID: r.RequestID, CommandID: r.CommandID, Type: r.Type, ConversationID: r.ConversationID, Status: r.Status, Duplicate: r.Duplicate,
		WorkID: r.WorkID, WorkStatus: r.WorkStatus, Mode: r.Mode, RunID: r.RunID, Scope: r.Scope, Detail: r.Detail}
}
