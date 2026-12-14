package localclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
)

// ProfileWork lists active and recently finished subagents with their ancestors.
func (c *Client) ProfileWork(ctx context.Context) (localapi.ProfileWork, error) {
	return get[localapi.ProfileWork](c, ctx, c.scoped("/work"), nil)
}

// Settled reports whether the work of conv and its whole subtree is finished.
func (c *Client) Settled(ctx context.Context, conv string) (localapi.Settlement, error) {
	return get[localapi.Settlement](c, ctx, c.conversationPath(conv, "/settled"), nil)
}

// ProfileShells lists running shells across the profile.
func (c *Client) ProfileShells(ctx context.Context) (localapi.ShellList, error) {
	return get[localapi.ShellList](c, ctx, c.scoped("/shells"), nil)
}

// CancelAgent stops one subagent of conv (an ancestor) and its descendants.
func (c *Client) CancelAgent(ctx context.Context, requestID, conv, childID string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandAgentCancel, conv, localapi.AgentCancelPayload{ChildID: childID})
}

// CancelQueued cancels the listed queued inputs that are still pending;
// Receipt.Detail maps each id to its outcome.
func (c *Client) CancelQueued(ctx context.Context, requestID, conv string, workIDs []string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandQueueCancel, conv, localapi.QueueCancelPayload{WorkIDs: workIDs})
}

// StageAttachment uploads pasted bytes (at most localapi.MaxAttachmentBytes) for a later input of conv.
func (c *Client) StageAttachment(ctx context.Context, conv, name, mime string, data []byte) (localapi.StagedAttachment, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://stead"+c.conversationPath(conv, "/attachments"), bytes.NewReader(data))
	if err != nil {
		return localapi.StagedAttachment{}, err
	}
	request.Header.Set("Content-Type", mime)
	request.Header.Set(localapi.AttachmentNameHeader, name)
	return c.stage(request)
}

// StageAttachmentPath asks the daemon to copy the local file at path for a later input of conv.
func (c *Client) StageAttachmentPath(ctx context.Context, conv, path string) (localapi.StagedAttachment, error) {
	body, err := json.Marshal(localapi.StagePathRequest{Path: path})
	if err != nil {
		return localapi.StagedAttachment{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://stead"+c.conversationPath(conv, "/attachments/path"), bytes.NewReader(body))
	if err != nil {
		return localapi.StagedAttachment{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	return c.stage(request)
}

func (c *Client) stage(request *http.Request) (localapi.StagedAttachment, error) {
	var staged localapi.StagedAttachment
	response, err := c.http.Do(request)
	if err != nil {
		return staged, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return staged, err
	}
	if response.StatusCode != http.StatusCreated {
		var e localapi.Error
		if json.Unmarshal(body, &e) != nil || e.Code == "" {
			e = localapi.Error{Code: "http_error", Message: http.StatusText(response.StatusCode)}
		}
		return staged, &Error{Status: response.StatusCode, Code: e.Code, Message: e.Message, Retryable: e.Retryable, Details: e.Details}
	}
	return staged, json.Unmarshal(body, &staged)
}
