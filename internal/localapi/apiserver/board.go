package apiserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/boardfiles"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
)

// boardKey maps the {scope} path segment to the engine's board key: "" for the
// unnamed global board, a named global scope as is (the engine checks the
// slug), else an existing conversation ID.
func (s *server) boardKey(r *http.Request) (string, error) {
	scope := r.PathValue("scope")
	if scope == localapi.BoardGlobal {
		return "", nil
	}
	if strings.HasPrefix(scope, localapi.BoardGlobal+":") {
		return scope, nil
	}
	_, err := s.conversationView(r.Context(), scope)
	return scope, err
}

func boardError(err error) error {
	switch {
	case errors.Is(err, engine.ErrBoardNotFound):
		return notFound("board")
	case errors.Is(err, engine.ErrBoardConflict), errors.Is(err, engine.ErrBoardAccessChanged):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	case errors.Is(err, engine.ErrBoardInvalid):
		return invalid("%s", err.Error())
	case errors.Is(err, engine.ErrBoardRateLimited):
		return apiError(http.StatusTooManyRequests, localapi.CodeOverloaded, err.Error())
	}
	return err
}

func (s *server) board(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	b, err := s.Engine.ReadBoard(r.Context(), key)
	if err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, localapi.Board(b))
}

func (s *server) boards(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Engine.ListBoards(r.Context())
	if err != nil {
		return err
	}
	boards := make([]localapi.BoardSummary, len(list))
	for i, b := range list {
		boards[i] = localapi.BoardSummary(b)
	}
	return writeJSON(w, http.StatusOK, boards)
}

// boardData is GET /boards/{scope}/data?revision=N[&force=true]: the live data
// of the shown revision, passed through as the engine encodes it.
func (s *server) boardData(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return invalid("revision must be the shown board revision")
	}
	force := false
	if query.Has("force") {
		if force, err = strconv.ParseBool(query.Get("force")); err != nil {
			return invalid("force must be a boolean")
		}
	}
	data, err := s.Engine.BoardData(r.Context(), key, revision, force)
	if err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, data)
}

func (s *server) boardPin(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	var req localapi.BoardPinRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if err = s.Engine.PinBoard(r.Context(), key, req.Pinned); err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

func (s *server) boardState(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	var req localapi.BoardStateRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if err = s.Engine.SetBoardState(r.Context(), key, req.Revision, req.State); err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

func (s *server) boardAccess(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	var req localapi.BoardAccessRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if err = s.Engine.AnswerBoardAccess(r.Context(), key, req.ID, req.Action); err != nil {
		return boardError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

var boardFilesStatus = map[string]int{
	boardfiles.NoAccess: http.StatusForbidden, boardfiles.ReadOnly: http.StatusForbidden,
	boardfiles.Stale: http.StatusConflict, boardfiles.Exists: http.StatusConflict, boardfiles.Conflict: http.StatusConflict,
	boardfiles.Invalid: http.StatusBadRequest, boardfiles.NotFound: http.StatusNotFound,
	boardfiles.TooLarge: http.StatusRequestEntityTooLarge, boardfiles.NotText: http.StatusUnprocessableEntity,
	boardfiles.NotMedia: http.StatusUnprocessableEntity, boardfiles.TextOnly: http.StatusForbidden,
	boardfiles.RateLimited: http.StatusTooManyRequests, boardfiles.Unavailable: http.StatusServiceUnavailable,
}

func boardFilesError(err error) error {
	var refused *boardfiles.Error
	if errors.As(err, &refused) {
		return apiError(boardFilesStatus[refused.Code], refused.Code, refused.Message)
	}
	return boardError(err)
}

func (s *server) boardFiles(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
	if err != nil {
		return err
	}
	var req localapi.BoardFilesRequest
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	out, err := s.Engine.BoardFiles(r.Context(), key, req.Revision, req.Grant, req.Op, req.Args)
	if err != nil {
		return boardFilesError(err)
	}
	return writeJSON(w, http.StatusOK, out)
}

// boardMediaCall reads what GET and POST /boards/{scope}/media have in common:
// ?revision=N&grant=ID&path=P, as in a BoardFilesRequest, and the number of bytes ?NAME=N.
func (s *server) boardMediaCall(r *http.Request, name string) (key string, revision, n int64, query url.Values, err error) {
	if key, err = s.boardKey(r); err != nil {
		return
	}
	query = r.URL.Query()
	if revision, err = strconv.ParseInt(query.Get("revision"), 10, 64); err != nil {
		err = invalid("revision must be the shown board revision")
	} else if n, err = strconv.ParseInt(query.Get(name), 10, 64); err != nil || n < 0 {
		err = invalid("%s must be a number of bytes", name)
	}
	return
}

// boardMedia sends the piece of a picture, video or audio file that starts at
// ?offset=N, with ?version=V of the first piece for all others. The type is always
// that of a download, so that no file runs as a document in the origin of a Stead page.
func (s *server) boardMedia(w http.ResponseWriter, r *http.Request) error {
	key, revision, offset, query, err := s.boardMediaCall(r, "offset")
	if err != nil {
		return err
	}
	media, err := s.Engine.BoardMedia(r.Context(), key, revision, query.Get("grant"), query.Get("path"), offset, query.Get("version"))
	if err != nil {
		return boardFilesError(err)
	}
	about, err := json.Marshal(media)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(media.Piece)))
	h.Set(localapi.BoardMediaHeader, string(about))
	_, err = w.Write(media.Piece)
	return err
}

// createBoardPicture stores the body, of ?size=N bytes, as a new picture.
func (s *server) createBoardPicture(w http.ResponseWriter, r *http.Request) error {
	key, revision, size, query, err := s.boardMediaCall(r, "size")
	if err != nil {
		return err
	}
	saved, err := s.Engine.CreateBoardPicture(r.Context(), key, revision, query.Get("grant"), query.Get("path"), size, r.Body)
	if err != nil {
		return boardFilesError(err)
	}
	return writeJSON(w, http.StatusOK, saved)
}

func (s *server) boardAction(w http.ResponseWriter, r *http.Request) error {
	key, err := s.boardKey(r)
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
	target, text, release, err := s.Engine.BoardAction(r.Context(), key, req.Revision, req.Label, req.Payload)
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
