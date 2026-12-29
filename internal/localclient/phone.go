package localclient

import (
	"context"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
)

// The iPhone of a host, for every agent; the owner's Unix socket only.

func (c *Client) Phone(ctx context.Context) (localapi.Phone, error) {
	return get[localapi.Phone](c, ctx, "/v1/phone", nil)
}

func (c *Client) PairPhone(ctx context.Context, listen string) (localapi.PhonePairing, error) {
	var out localapi.PhonePairing
	return out, c.do(ctx, http.MethodPost, "/v1/phone/pair", nil, localapi.PhonePairRequest{Listen: listen}, &out)
}

// ApprovePhone trusts the waiting iPhone that shows code.
func (c *Client) ApprovePhone(ctx context.Context, pairing, code string) (localapi.Phone, error) {
	var out localapi.Phone
	return out, c.do(ctx, http.MethodPost, "/v1/phone/approve", nil, localapi.PhoneApproveRequest{Pairing: pairing, Code: code}, &out)
}

func (c *Client) CancelPhonePairing(ctx context.Context, pairing string) error {
	return c.do(ctx, http.MethodPost, "/v1/phone/cancel", nil, localapi.PhoneCancelRequest{Pairing: pairing}, nil)
}

func (c *Client) RevokePhone(ctx context.Context) (localapi.Phone, error) {
	var out localapi.Phone
	return out, c.do(ctx, http.MethodPost, "/v1/phone/revoke", nil, nil, &out)
}
