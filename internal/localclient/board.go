package localclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/nickspopov/stead/internal/localapi"
)

// Board reads a board; scope is localapi.BoardGlobal or a conversation ID.
func (c *Client) Board(ctx context.Context, scope string) (localapi.Board, error) {
	return get[localapi.Board](c, ctx, c.scoped("/boards/"+url.PathEscape(scope)), nil)
}

// SetBoardState persists the board's UI state object.
func (c *Client) SetBoardState(ctx context.Context, scope string, revision int64, state json.RawMessage) error {
	return c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/state"), nil, localapi.BoardStateRequest{Revision: revision, State: state}, nil)
}

// BoardAction admits an owner click in a board as input to its conversation.
func (c *Client) BoardAction(ctx context.Context, scope string, action localapi.BoardActionRequest) (localapi.Receipt, error) {
	var receipt localapi.Receipt
	err := c.do(ctx, http.MethodPost, c.scoped("/boards/"+url.PathEscape(scope)+"/action"), nil, action, &receipt)
	return receipt, err
}
