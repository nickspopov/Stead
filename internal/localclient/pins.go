package localclient

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
)

// Pin pins or unpins one conversation for every client.
func (c *Client) Pin(ctx context.Context, requestID, conv string, pinned bool) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationPin, conv, localapi.PinPayload{Pinned: pinned})
}

// ImportPins hands over pins a client kept for itself; it is safe to repeat.
func (c *Client) ImportPins(ctx context.Context, conversations []string) error {
	_, err := post[struct{}](c, ctx, c.scoped("/pins/import"), localapi.PinImport{ConversationIDs: conversations})
	return err
}
