package localclient

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nickspopov/stead/internal/localapi"
)

// The subscription login of the host, for every agent; the owner's Unix socket only.

func (c *Client) SignIn(ctx context.Context) (localapi.SignIn, error) {
	return c.signIn(ctx, http.MethodGet, "", nil)
}

// StartSignIn begins a login; replace allows to replace a stored one.
func (c *Client) StartSignIn(ctx context.Context, provider string, replace bool) (localapi.SignIn, error) {
	return c.signIn(ctx, http.MethodPost, "", localapi.SignInRequest{Provider: provider, Replace: replace})
}

func (c *Client) CancelSignIn(ctx context.Context, id string) (localapi.SignIn, error) {
	return c.signIn(ctx, http.MethodPost, "/"+url.PathEscape(id)+"/cancel", nil)
}

// OpenSignIn opens the browser of a waiting login again.
func (c *Client) OpenSignIn(ctx context.Context, id string) (localapi.SignIn, error) {
	return c.signIn(ctx, http.MethodPost, "/"+url.PathEscape(id)+"/open", nil)
}

func (c *Client) signIn(ctx context.Context, method, path string, body any) (localapi.SignIn, error) {
	var out localapi.SignIn
	return out, c.do(ctx, method, "/v1/signin"+path, nil, body, &out)
}
