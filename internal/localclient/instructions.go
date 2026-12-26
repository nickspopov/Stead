package localclient

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
)

// OwnerInstructions reads the profile's owner instructions and revision.
func (c *Client) OwnerInstructions(ctx context.Context) (localapi.OwnerInstructionsView, error) {
	return get[localapi.OwnerInstructionsView](c, ctx, c.scoped("/instructions"), nil)
}

// SaveOwnerInstructions writes the profile's owner instructions at the expected revision.
func (c *Client) SaveOwnerInstructions(ctx context.Context, request localapi.OwnerInstructionsRequest) (localapi.OwnerInstructionsView, error) {
	return post[localapi.OwnerInstructionsView](c, ctx, c.scoped("/instructions"), request)
}
