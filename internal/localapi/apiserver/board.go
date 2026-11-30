package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
)

// boardConversation maps the {scope} path segment to the engine's board key:
// "" for the global board, else an existing conversation ID.
func (s *server) boardConversation(r *http.Request) (string, error) {
	scope := r.PathValue("scope")
	if scope == localapi.BoardGlobal {
		return "", nil
	}
	_, err := s.conversationView(r.Context(), scope)
	return scope, err
}

func boardError(err error) error {
	switch {
	case errors.Is(err, engine.ErrBoardNotFound):
		return notFound("board")
	case errors.Is(err, engine.ErrBoardConflict):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	case errors.Is(err, engine.ErrBoardInvalid):
		return invalid("%s", err.Error())
	case errors.Is(err, engine.ErrBoardRateLimited):
		return apiError(http.StatusTooManyRequests, localapi.CodeOverloaded, err.Error())
	}
	return err
}

func (s *server) board(w http.ResponseWriter, r *http.Request) error {
	conversation, err := s.boardConversation(r)
	if err != nil {
		return err
	}
	b, err := s.Engine.ReadBoard(r.Context(), conversation)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.Board(b))
}

func (s *server) boardState(w http.ResponseWriter, r *http.Request) error {
	conversation, err := s.boardConversation(r)
	if err != nil {
		return err
	}
	var req localapi.BoardStateRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if err = s.Engine.SetBoardState(r.Context(), conversation, req.Revision, req.State); err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

func (s *server) boardAction(w http.ResponseWriter, r *http.Request) error {
	conversation, err := s.boardConversation(r)
	if err != nil {
		return err
	}
	var req localapi.BoardActionRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if !validRequestID(req.RequestID) {
		return invalid("request_id must be 1..%d printable bytes without spaces or '/'", maxRequestIDBytes)
	}
	target, text, release, err := s.Engine.BoardAction(r.Context(), conversation, req.Revision, req.Label, req.Payload)
	if err != nil {
		return boardError(err)
	}
	admitted, err := receipt(s.Host.SendInput(r.Context(), host.InputRequest{RequestID: req.RequestID, ConversationID: target, Text: text, Mode: host.ModeFollowUp}))
	if err != nil {
		release()
		return err
	}
	return writeJSON(w, http.StatusAccepted, admitted)
}
