package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Chat reads one page of the profile's Resident chat; before "" is the newest page.
func (a *App) Chat(profile, conversationID, before string, limit int) (Reply[localapi.ChatPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ChatPage, error) {
		return c.Chat(ctx, conversationID, before, limit)
	})
}
