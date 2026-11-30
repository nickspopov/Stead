package localclient

import "context"

// Do sends one JSON request to path and decodes a 2xx response into out (nil
// skips it). Profile paths need a client from Profile.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	return c.do(ctx, method, path, nil, body, out)
}
