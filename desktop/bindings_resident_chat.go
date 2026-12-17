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

// ChatAround reads the Resident chat around the item with Chat key key.
func (a *App) ChatAround(profile, conversationID, key string, limit int) (Reply[localapi.ChatPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ChatPage, error) {
		return c.ChatAround(ctx, conversationID, key, limit)
	})
}

// ChatAfter reads the Resident chat items after a page's next_after cursor.
func (a *App) ChatAfter(profile, conversationID, after string, limit int) (Reply[localapi.ChatPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ChatPage, error) {
		return c.ChatAfter(ctx, conversationID, after, limit)
	})
}
