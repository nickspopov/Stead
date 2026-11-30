package localclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// Attachment opens the bytes of one stored image of message mid in conv.
// Artifact opens the bytes of one published artifact. Both forward rng as the
// Range header when it is not empty. The caller closes the body and reads the
// status: a non-2xx response is returned as is (404, 410 gone, 422).
func (c *Client) Attachment(ctx context.Context, conv string, mid int64, index int, rng string) (*http.Response, error) {
	return c.media(ctx, c.conversationPath(conv, "/messages/"+strconv.FormatInt(mid, 10)+"/attachments/"+strconv.Itoa(index)), rng)
}

// StagedFile reads an owner file staged by StageAttachment or StageAttachmentPath.
func (c *Client) StagedFile(ctx context.Context, conv, id, rng string) (*http.Response, error) {
	return c.media(ctx, c.conversationPath(conv, "/attachments/"+url.PathEscape(id)), rng)
}

// DeleteStaged removes an unsent staged file of conv.
func (c *Client) DeleteStaged(ctx context.Context, conv, id string) error {
	return c.do(ctx, http.MethodDelete, c.conversationPath(conv, "/attachments/"+url.PathEscape(id)), nil, nil, nil)
}

// StagedPath and AttachmentPath answer the resolved artifact path of a staged
// file or of file attachment index of message mid.
func (c *Client) StagedPath(ctx context.Context, conv, id string) (string, error) {
	var out localapi.AttachmentPath
	err := c.do(ctx, http.MethodGet, c.conversationPath(conv, "/attachments/"+url.PathEscape(id)+"/path"), nil, nil, &out)
	return out.Path, err
}

func (c *Client) AttachmentPath(ctx context.Context, conv string, mid int64, index int) (string, error) {
	var out localapi.AttachmentPath
	err := c.do(ctx, http.MethodGet, c.conversationPath(conv, "/messages/"+strconv.FormatInt(mid, 10)+"/attachments/"+strconv.Itoa(index)+"/path"), nil, nil, &out)
	return out.Path, err
}

func (c *Client) Artifact(ctx context.Context, aid int64, rng string) (*http.Response, error) {
	return c.media(ctx, c.scoped("/artifacts/"+strconv.FormatInt(aid, 10)), rng)
}

func (c *Client) media(ctx context.Context, path, rng string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://stead"+path, nil)
	if err != nil {
		return nil, err
	}
	if rng != "" {
		request.Header.Set("Range", rng)
	}
	return c.http.Do(request)
}
