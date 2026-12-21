package localclient

import (
	"context"
	"net/url"

	"github.com/nickspopov/stead/internal/localapi"
)

// ControlJob sends job.pause, job.resume or job.cancel for one job.
func (c *Client) ControlJob(ctx context.Context, requestID, command, jobID string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, command, "", localapi.JobControlPayload{JobID: jobID})
}

// Occurrences lists a job's occurrences, newest first.
func (c *Client) Occurrences(ctx context.Context, jobID string) (localapi.OccurrenceList, error) {
	return get[localapi.OccurrenceList](c, ctx, c.scoped("/jobs/"+url.PathEscape(jobID)+"/occurrences"), nil)
}

// Rename renames a local root conversation.
func (c *Client) Rename(ctx context.Context, requestID, conv, name string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationRename, conv, localapi.RenamePayload{Name: name})
}

// SetBackground toggles whether an ordinary root conversation is in Background.
func (c *Client) SetBackground(ctx context.Context, requestID, conv string, background bool) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationBackground, conv, localapi.BackgroundPayload{Background: background})
}

// Search finds message text across conversations, newest first; limit 0 means the server default.
func (c *Client) Search(ctx context.Context, query string, limit int) (localapi.SearchResults, error) {
	return get[localapi.SearchResults](c, ctx, c.scoped("/search"), values("q", query, "limit", itoa(limit)))
}

// MemorySearch searches committed memory; revision "" means the current one.
func (c *Client) MemorySearch(ctx context.Context, query, revision string) (localapi.MemorySearchResults, error) {
	return get[localapi.MemorySearchResults](c, ctx, c.scoped("/memory/search"), values("q", query, "revision", revision))
}
