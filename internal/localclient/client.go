// Package localclient is the one Go client of the daemon's local API, shared by
// the TUI and the desktop app. It speaks HTTP over the home's private Unix
// socket and never starts a daemon.
package localclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

// Error is a definitive structured rejection from the daemon. A transport
// failure is returned as a plain error instead: its outcome is unknown, so a
// command must be checked with Receipt or retried with the same request ID.
type Error struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
	// Accepted: the command was durably admitted before failing; inspect CommandID.
	Accepted  bool
	CommandID string
	Details   map[string]string
}

func (e *Error) Error() string {
	return fmt.Sprintf("local API %d %s: %s", e.Status, e.Code, e.Message)
}

// Client talks to one daemon. Daemon-wide calls (Info, Profiles, Models,
// Subscribe) work on any client; profile-scoped calls need a client from Profile.
type Client struct {
	socket  string
	http    *http.Client
	profile string
}

// Profile returns a client scoped to profile id that shares the connection pool.
func (c *Client) Profile(id string) *Client {
	scoped := *c
	scoped.profile = id
	return &scoped
}

// New connects to the daemon owning home. It fails when the endpoint is not a
// private socket of the current user; it never starts a daemon.
func New(home string) (*Client, error) {
	socket, err := service.SocketPath(home)
	if err != nil {
		return nil, err
	}
	return NewSocket(socket)
}

// NewSocket uses an explicit socket path (tests, diagnostics).
func NewSocket(socket string) (*Client, error) {
	if err := checkSocket(socket); err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := checkSocket(socket); err != nil {
				return nil, err
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err != nil {
				return nil, err
			}
			if err = localapi.VerifyPeer(conn); err != nil {
				conn.Close()
				return nil, fmt.Errorf("local API server: %w", err)
			}
			return conn, nil
		},
		MaxIdleConns:       4,
		DisableCompression: true,
	}
	return &Client{socket: socket, http: &http.Client{Transport: transport}}, nil
}

func checkSocket(socket string) error {
	info, err := os.Lstat(socket)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSocket == 0 || !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("unsafe local API endpoint %s: require a socket owned by this user and inaccessible to others", socket)
	}
	return nil
}

// Close releases idle connections. Open subscriptions end with their contexts.
func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	if strings.HasPrefix(path, profilesPrefix) && c.profile == "" {
		return errors.New("localclient: profile-scoped call on an unscoped client; use Client.Profile")
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	target := "http://stead" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		var body localapi.Error
		if json.Unmarshal(data, &body) != nil || body.Code == "" {
			body = localapi.Error{Code: "http_error", Message: http.StatusText(response.StatusCode)}
		}
		return &Error{Status: response.StatusCode, Code: body.Code, Message: body.Message, Retryable: body.Retryable, Accepted: body.Accepted, CommandID: body.CommandID, Details: body.Details}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// maxResponseBytes bounds one JSON response; server pages are far smaller.
const maxResponseBytes = 32 << 20

func get[T any](c *Client, ctx context.Context, path string, query url.Values) (T, error) {
	var out T
	err := c.do(ctx, http.MethodGet, path, query, nil, &out)
	return out, err
}

const profilesPrefix = "/v1/profiles/"

func (c *Client) scoped(path string) string {
	return profilesPrefix + url.PathEscape(c.profile) + path
}

func (c *Client) conversationPath(conv, suffix string) string {
	return c.scoped("/conversations/" + url.PathEscape(conv) + suffix)
}

func values(pairs ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	return q
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (c *Client) Info(ctx context.Context) (localapi.Info, error) {
	info, err := get[localapi.Info](c, ctx, "/v1/info", nil)
	if err == nil && info.ProtocolVersion != localapi.ProtocolVersion {
		return info, fmt.Errorf("local API protocol %d, client supports %d", info.ProtocolVersion, localapi.ProtocolVersion)
	}
	return info, err
}

// Conversations lists roots by default; "child" lists task agents and "archive" lists imported history.
// Pass the previous NextCursor to read the next page.
func (c *Client) Conversations(ctx context.Context, origin string, limit int, cursor string) (localapi.ConversationList, error) {
	return get[localapi.ConversationList](c, ctx, c.scoped("/conversations"), values("origin", origin, "limit", itoa(limit), "cursor", cursor))
}

func (c *Client) Snapshot(ctx context.Context, conv string, limit int) (localapi.Snapshot, error) {
	return get[localapi.Snapshot](c, ctx, c.conversationPath(conv, "/snapshot"), values("limit", itoa(limit)))
}

func (c *Client) History(ctx context.Context, conv string, before int64, limit int) (localapi.HistoryPage, error) {
	return get[localapi.HistoryPage](c, ctx, c.conversationPath(conv, "/history"), values("before", strconv.FormatInt(before, 10), "limit", itoa(limit)))
}

func (c *Client) Work(ctx context.Context, root string) (localapi.WorkTree, error) {
	return get[localapi.WorkTree](c, ctx, c.conversationPath(root, "/work"), nil)
}

// Jobs lists schedules; conv "" means all conversations.
func (c *Client) Jobs(ctx context.Context, conv string) (localapi.JobList, error) {
	return get[localapi.JobList](c, ctx, c.scoped("/jobs"), values("conversation_id", conv))
}

func (c *Client) Shells(ctx context.Context, conv string) (localapi.ShellList, error) {
	return get[localapi.ShellList](c, ctx, c.conversationPath(conv, "/shells"), nil)
}

func (c *Client) ShellTail(ctx context.Context, conv, shellID string, lines int) (localapi.ShellTail, error) {
	return get[localapi.ShellTail](c, ctx, c.conversationPath(conv, "/shells/"+url.PathEscape(shellID)+"/tail"), values("lines", itoa(lines)))
}

func (c *Client) Kernel(ctx context.Context, conv string) (localapi.KernelSummary, error) {
	return get[localapi.KernelSummary](c, ctx, c.conversationPath(conv, "/kernel"), nil)
}

func (c *Client) Timings(ctx context.Context, conv string, last int) (localapi.Timings, error) {
	return get[localapi.Timings](c, ctx, c.conversationPath(conv, "/timings"), values("last", itoa(last)))
}

func (c *Client) RunEvents(ctx context.Context, conv, runID string) (localapi.RunEvents, error) {
	return get[localapi.RunEvents](c, ctx, c.conversationPath(conv, "/timings/"+url.PathEscape(runID)+"/events"), nil)
}

// MemoryTree lists one directory; revision "" resolves HEAD and the response
// carries the revision to pin for further reads.
func (c *Client) MemoryTree(ctx context.Context, revision, dir string) (localapi.MemoryListing, error) {
	return get[localapi.MemoryListing](c, ctx, c.scoped("/memory/tree"), values("revision", revision, "dir", dir))
}

// MemoryStats reads memory read counts for revision; "" resolves HEAD.
func (c *Client) MemoryStats(ctx context.Context, revision string) (localapi.MemoryStats, error) {
	return get[localapi.MemoryStats](c, ctx, c.scoped("/memory/stats"), values("revision", revision))
}

func (c *Client) MemoryFile(ctx context.Context, revision, path string) (localapi.MemoryFile, error) {
	return get[localapi.MemoryFile](c, ctx, c.scoped("/memory/file"), values("revision", revision, "path", path))
}

// MemoryHistory pages the versions of one file at a pinned revision; cursor
// "" is the newest page, else a page's NextCursor.
func (c *Client) MemoryHistory(ctx context.Context, revision, path, cursor string, limit int) (localapi.MemoryHistory, error) {
	return get[localapi.MemoryHistory](c, ctx, c.scoped("/memory/history"), values("revision", revision, "path", path, "cursor", cursor, "limit", itoa(limit)))
}

// MemoryVersion reads a file at commit beside its first parent's version.
func (c *Client) MemoryVersion(ctx context.Context, revision, commit, path string) (localapi.MemoryVersionPair, error) {
	return get[localapi.MemoryVersionPair](c, ctx, c.scoped("/memory/version"), values("revision", revision, "commit", commit, "path", path))
}

func (c *Client) Model(ctx context.Context, conv string) (localapi.ModelState, error) {
	return get[localapi.ModelState](c, ctx, c.conversationPath(conv, "/model"), nil)
}

// Profiles lists the agents the daemon serves.
func (c *Client) Profiles(ctx context.Context) (localapi.ProfileList, error) {
	return get[localapi.ProfileList](c, ctx, "/v1/profiles", nil)
}

// Models is the daemon's pinned model catalog.
func (c *Client) Models(ctx context.Context) (localapi.ModelCatalog, error) {
	return get[localapi.ModelCatalog](c, ctx, "/v1/models", nil)
}

// ContextSizes lists the known context sizes of the profile's models; with
// refresh the daemon first asks the provider when they are old.
func (c *Client) ContextSizes(ctx context.Context, refresh bool) (localapi.ContextSizes, error) {
	var query url.Values
	if refresh {
		query = values("refresh", "true")
	}
	return get[localapi.ContextSizes](c, ctx, c.scoped("/models/context"), query)
}

// SetContextSize chooses the "standard" or "maximum" size of a model for every
// conversation of the profile, from its next run; repeating it is harmless.
func (c *Client) SetContextSize(ctx context.Context, provider, model, size string) (localapi.ContextSizes, error) {
	var out localapi.ContextSizes
	err := c.do(ctx, http.MethodPost, c.scoped("/models/context"), nil, localapi.ContextSizeChoice{Provider: provider, Model: model, Size: size}, &out)
	return out, err
}

// HostResources samples the daemon's process tree (cached by the daemon for 2 s).
func (c *Client) HostResources(ctx context.Context) (localapi.HostResources, error) {
	return get[localapi.HostResources](c, ctx, "/v1/host/resources", nil)
}

// Receipt resolves a command whose response was lost.
func (c *Client) Receipt(ctx context.Context, requestID string) (localapi.Receipt, error) {
	return get[localapi.Receipt](c, ctx, c.scoped("/commands/"+url.PathEscape(requestID)), nil)
}

// Command posts one command. Retry a lost response with the same RequestID.
func (c *Client) Command(ctx context.Context, command localapi.Command) (localapi.Receipt, error) {
	var receipt localapi.Receipt
	err := c.do(ctx, http.MethodPost, c.scoped("/commands"), nil, command, &receipt)
	return receipt, err
}

func (c *Client) command(ctx context.Context, requestID, kind, conv string, payload any) (localapi.Receipt, error) {
	if requestID == "" {
		return localapi.Receipt{}, errors.New("request ID is required")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return localapi.Receipt{}, err
	}
	return c.Command(ctx, localapi.Command{RequestID: requestID, Type: kind, ConversationID: conv, Payload: raw})
}

func (c *Client) CreateConversation(ctx context.Context, requestID string, conversation localapi.CreateConversationPayload) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationCreate, "", conversation)
}

// Submit sends input with mode localapi.ModeFollowUp or localapi.ModeSteer.
func (c *Client) Submit(ctx context.Context, requestID, conv, text, mode string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandInputSubmit, conv, localapi.InputPayload{Text: text, Mode: mode})
}

// Deliver admits a channel message (localapi.CommandChannelDeliver) under its
// derived request ID.
func (c *Client) Deliver(ctx context.Context, conv string, p localapi.ChannelPayload) (localapi.Receipt, error) {
	return c.command(ctx, localapi.ChannelRequestID(p.Channel, p.ID), localapi.CommandChannelDeliver, conv, p)
}

// Stop is the broad conversation stop (see localapi.StopPayload); the caller
// must have shown that scope to the owner.
func (c *Client) Stop(ctx context.Context, requestID, conv, expectedRunID string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationStop, conv, localapi.StopPayload{ExpectedRunID: expectedRunID, Scope: localapi.StopScopeConversation})
}

// StopSubtree stops the conversation and its working subagents at any depth
// (localapi.StopScopeSubtree); on a settled subtree it changes nothing and
// the receipt has an empty Scope.
func (c *Client) StopSubtree(ctx context.Context, requestID, conv string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandConversationStop, conv, localapi.StopPayload{Scope: localapi.StopScopeSubtree})
}

func (c *Client) SetModel(ctx context.Context, requestID, conv, provider, model, thinking string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandModelSet, conv, localapi.ModelSetPayload{Provider: provider, Model: model, Thinking: thinking})
}

// NativeConnectors lists the connectors of the owner's claude.ai account; it
// takes several seconds.
func (c *Client) NativeConnectors(ctx context.Context) (localapi.NativeToolList, error) {
	return get[localapi.NativeToolList](c, ctx, c.scoped("/native-tools/connectors"), nil)
}

// NativeTools lists the claude CLI's built-in tools.
func (c *Client) NativeTools(ctx context.Context) (localapi.NativeToolList, error) {
	return get[localapi.NativeToolList](c, ctx, c.scoped("/native-tools"), nil)
}

// SetNativeTool turns a native tool of a claude-cli conversation on or off.
func (c *Client) SetNativeTool(ctx context.Context, requestID, conv, tool string, on bool) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandNativeToolsSet, conv, localapi.NativeToolPayload{Tool: tool, On: &on})
}

// SetDefaultModel changes the home default (model.set_default).
func (c *Client) SetDefaultModel(ctx context.Context, requestID, provider, model, thinking string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandModelSetDefault, "", localapi.ModelSetPayload{Provider: provider, Model: model, Thinking: thinking})
}
