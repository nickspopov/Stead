package localclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// Content reads one page of a bounded row field; pass the previous
// NextOffset to continue. limit 0 means the server maximum.
func (c *Client) Content(ctx context.Context, conv string, messageID int64, field string, offset, limit int) (localapi.ContentPage, error) {
	return get[localapi.ContentPage](c, ctx, c.conversationPath(conv, "/messages/"+strconv.FormatInt(messageID, 10)+"/content"),
		values("field", field, "offset", strconv.Itoa(offset), "limit", itoa(limit)))
}

// FullContent reads every page of a field and joins them.
func (c *Client) FullContent(ctx context.Context, conv string, messageID int64, field string) (string, error) {
	var text []byte
	offset := 0
	for {
		page, err := c.Content(ctx, conv, messageID, field, offset, 0)
		if err != nil {
			return "", err
		}
		text = append(text, page.Text...)
		if page.NextOffset == nil {
			return string(text), nil
		}
		offset = *page.NextOffset
	}
}

func (c *Client) Runtime(ctx context.Context, conv string) (localapi.RuntimeReport, error) {
	return get[localapi.RuntimeReport](c, ctx, c.conversationPath(conv, "/runtime"), nil)
}

func (c *Client) Context(ctx context.Context, conv string) (localapi.ContextState, error) {
	return get[localapi.ContextState](c, ctx, c.conversationPath(conv, "/context"), nil)
}

// Skills lists the profile skills; a conversation adds its project skills.
func (c *Client) Skills(ctx context.Context, conv string) (localapi.SkillList, error) {
	return get[localapi.SkillList](c, ctx, c.scoped("/skills"), values("conversation_id", conv))
}

func (c *Client) Skill(ctx context.Context, conv, name string) (localapi.SkillFile, error) {
	return get[localapi.SkillFile](c, ctx, c.scoped("/skills/"+url.PathEscape(name)), values("conversation_id", conv))
}

func (c *Client) MCPConnections(ctx context.Context) (localapi.MCPConnectionList, error) {
	return get[localapi.MCPConnectionList](c, ctx, c.scoped("/mcp/connections"), nil)
}

// MCPTools contacts the MCP server; call it only when the owner looks at the connections.
func (c *Client) MCPTools(ctx context.Context, connection string) (localapi.MCPToolList, error) {
	return get[localapi.MCPToolList](c, ctx, c.scoped("/mcp/connections/"+url.PathEscape(connection)+"/tools"), nil)
}

func (c *Client) SwitchMCP(ctx context.Context, w localapi.MCPSwitch) error {
	return c.do(ctx, http.MethodPost, c.scoped("/mcp/switch"), nil, w, nil)
}

// Compact requests compaction, which starts when the conversation is idle; settled means requested.
func (c *Client) Compact(ctx context.Context, requestID, conv, instructions string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandContextCompact, conv, localapi.CompactPayload{Instructions: instructions})
}
