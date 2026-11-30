package localclient

import (
	"context"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
)

// Profile lifecycle of a host root (stead host HTTP API). Daemon-wide:
// the profile id is an argument, any client may call them.

// NewProfile is the body of POST /v1/profiles. Empty ID derives it from Name;
// nil Copy copies human.md from From (default "default"), an empty Copy nothing.
type NewProfile struct {
	Name  string   `json:"name"`
	ID    string   `json:"id,omitempty"`
	Role  string   `json:"role,omitempty"`
	Model string   `json:"model,omitempty"`
	From  string   `json:"from,omitempty"`
	Copy  []string `json:"copy"`
}

// ProfileArchive answers DELETE /v1/profiles/{id}: Archive is the directory name under <root>/archive/.
type ProfileArchive struct {
	ID      string `json:"id"`
	Archive string `json:"archive"`
}

func (c *Client) CreateProfile(ctx context.Context, profile NewProfile) (localapi.Profile, error) {
	var out localapi.Profile
	return out, c.do(ctx, http.MethodPost, "/v1/profiles", nil, profile, &out)
}

func (c *Client) RenameProfile(ctx context.Context, id, name string) (localapi.Profile, error) {
	p := c.Profile(id)
	var out localapi.Profile
	return out, p.do(ctx, http.MethodPatch, p.scoped(""), nil, map[string]string{"name": name}, &out)
}

// ProfileLifecycle posts action start, stop or restart for profile id.
func (c *Client) ProfileLifecycle(ctx context.Context, id, action string) (localapi.Profile, error) {
	p := c.Profile(id)
	var out localapi.Profile
	return out, p.do(ctx, http.MethodPost, p.scoped("/"+action), nil, nil, &out)
}

func (c *Client) ArchiveProfile(ctx context.Context, id string) (ProfileArchive, error) {
	p := c.Profile(id)
	var out ProfileArchive
	return out, p.do(ctx, http.MethodDelete, p.scoped(""), nil, nil, &out)
}
