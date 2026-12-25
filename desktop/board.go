package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Boards lists the written global boards.
func (a *App) Boards(profile string) (Reply[[]localapi.BoardSummary], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) ([]localapi.BoardSummary, error) {
		return c.Boards(ctx)
	})
}

// Board reads a board; scope is "global", "global:<slug>" or a conversation ID.
func (a *App) Board(profile, scope string) (Reply[localapi.Board], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Board, error) { return c.Board(ctx, scope) })
}

// BoardData reads the live data of a board revision: {data?, version, sources}.
func (a *App) BoardData(profile, scope string, revision int64, force bool) (Reply[json.RawMessage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (json.RawMessage, error) {
		return c.BoardData(ctx, scope, revision, force)
	})
}

// PinBoard pins or unpins one global board for every client.
func (a *App) PinBoard(profile, scope string, pinned bool) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.PinBoard(ctx, scope, pinned)
	})
}

// SetBoardState persists SteadBoard.state for a board; state is a JSON object.
func (a *App) SetBoardState(profile, scope string, revision int64, state json.RawMessage) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.SetBoardState(ctx, scope, revision, state)
	})
}

// AnswerBoardAccess allows or refuses a board's file access request, or revokes its grant.
func (a *App) AnswerBoardAccess(profile, scope, id, action string) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.AnswerBoardAccess(ctx, scope, localapi.BoardAccessRequest{ID: id, Action: action})
	})
}

// BoardFiles runs one SteadBoard.files call; the page adds the shown revision and grant.
func (a *App) BoardFiles(profile, scope string, revision int64, grant, op string, args json.RawMessage) (Reply[json.RawMessage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (json.RawMessage, error) {
		return c.BoardFiles(ctx, scope, localapi.BoardFilesRequest{Revision: revision, Grant: grant, Op: op, Args: args})
	})
}

// BoardAction forwards a click-initiated SteadBoard.send; the page applies the user-activation guard.
func (a *App) BoardAction(profile, scope, requestID string, revision int64, label string, payload json.RawMessage) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.BoardAction(ctx, scope, localapi.BoardActionRequest{RequestID: requestID, Revision: revision, Label: label, Payload: payload})
	})
}
