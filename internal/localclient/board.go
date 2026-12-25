package localclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// Boards lists the written global boards.
func (c *Client) Boards(ctx context.Context) ([]localapi.BoardSummary, error) {
	return get[[]localapi.BoardSummary](c, ctx, c.scoped("/boards"), nil)
}

// Board reads a board; scope is localapi.BoardGlobal, BoardGlobal+":"+slug or a conversation ID.
func (c *Client) Board(ctx context.Context, scope string) (localapi.Board, error) {
	return get[localapi.Board](c, ctx, c.scoped("/boards/"+url.PathEscape(scope)), nil)
}

// BoardData reads the live data of a board's shown revision; force refreshes its sources now.
func (c *Client) BoardData(ctx context.Context, scope string, revision int64, force bool) (json.RawMessage, error) {
	query := url.Values{"revision": {strconv.FormatInt(revision, 10)}}
	if force {
		query.Set("force", "true")
	}
	return get[json.RawMessage](c, ctx, c.scoped("/boards/"+url.PathEscape(scope)+"/data"), query)
}

// PinBoard pins or unpins one global board for every client.
func (c *Client) PinBoard(ctx context.Context, scope string, pinned bool) error {
	return c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/pin"), nil, localapi.BoardPinRequest{Pinned: pinned}, nil)
}

// SetBoardState persists the board's UI state object.
func (c *Client) SetBoardState(ctx context.Context, scope string, revision int64, state json.RawMessage) error {
	return c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/state"), nil, localapi.BoardStateRequest{Revision: revision, State: state}, nil)
}

// AnswerBoardAccess sends the owner's answer to a board's file access request, or ends a grant.
func (c *Client) AnswerBoardAccess(ctx context.Context, scope string, answer localapi.BoardAccessRequest) error {
	return c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/access"), nil, answer, nil)
}

// BoardFiles runs one SteadBoard.files call.
func (c *Client) BoardFiles(ctx context.Context, scope string, call localapi.BoardFilesRequest) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/files"), nil, call, &out)
	return out, err
}

// BoardMedia sends GET (read a media file) or POST (create a picture from body)
// to a board's media route. Like Attachment it returns any status as it is.
func (c *Client) BoardMedia(ctx context.Context, method, scope string, query url.Values, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://stead"+c.scoped("/boards/"+url.PathEscape(scope)+"/media")+"?"+query.Encode(), body)
	if err != nil {
		return nil, err
	}
	return c.http.Do(request)
}

// BoardAction admits an owner click in a board as input to its conversation.
func (c *Client) BoardAction(ctx context.Context, scope string, action localapi.BoardActionRequest) (localapi.Receipt, error) {
	var receipt localapi.Receipt
	err := c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/action"), nil, action, &receipt)
	return receipt, err
}
