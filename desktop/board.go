package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Board reads a board; scope is "global" or a conversation ID.
func (a *App) Board(profile, scope string) (Reply[localapi.Board], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Board, error) { return c.Board(ctx, scope) })
}

// SetBoardState persists SteadBoard.state for a board; state is a JSON object.
func (a *App) SetBoardState(profile, scope string, revision int64, state json.RawMessage) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.SetBoardState(ctx, scope, revision, state)
	})
}

// BoardAction forwards a click-initiated SteadBoard.send; the page applies the user-activation guard.
func (a *App) BoardAction(profile, scope, requestID string, revision int64, label string, payload json.RawMessage) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.BoardAction(ctx, scope, localapi.BoardActionRequest{RequestID: requestID, Revision: revision, Label: label, Payload: payload})
	})
}
