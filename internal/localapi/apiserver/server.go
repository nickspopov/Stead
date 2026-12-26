package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nickspopov/stead/internal/localapi"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/hostres"
)

// Effective server bounds, advertised in localapi.Info.Limits.
var limits = localapi.Limits{
	MaxBodyBytes:       256 << 10,
	MaxInputBytes:      128 << 10,
	MaxPageRows:        50,
	MaxTextBytes:       16 << 10,
	MaxCodeBytes:       32 << 10,
	MaxTimingRuns:      100,
	MaxShellTailLines:  200,
	MaxShellTailBytes:  64 << 10,
	MaxMemoryBytes:     256 << 10,
	MaxWorkAgents:      256,
	MaxEventBytes:      16 << 10,
	MaxAttachmentBytes: localapi.MaxAttachmentBytes,
}

// Config wires the handler to one daemon. Host supplies commands and the read
// handles (Engine with Store, Tasks, Processes, Memory, Sessions); Hub must be
// the Engine's Observer.
type Config struct {
	Host         *host.Host
	Hub          *engine.Hub
	Instance     string
	SlackEnabled bool
	// State returns the service state for localapi.Info (for example "running").
	State func() string
	// ProfileID is the profile this handler serves; empty means DefaultProfile.
	ProfileID string
	// VoiceRoot is shared by the host's profiles, or the standalone agent home.
	VoiceRoot string
	// ChatReceipts, when set, fills the transport state of a Chat page's
	// Slack items before it is written.
	ChatReceipts func(context.Context, *localapi.ChatPage) error
	// SignIn is set by a daemon of one agent; a host serves it itself (HostConfig).
	SignIn SignIn
}

type server struct {
	Config
	Engine *engine.Engine
	home   string
	host   *hostres.Sampler
	// hostTitles caches owner titles for host samples by conversation id. Only
	// hostRegistry touches it, which runs under the sampler's lock.
	hostTitles map[string]hostTitle
	// goalErrors holds the last read error of a goal by conversation id.
	goalErrors sync.Map
}

type hostTitle struct {
	title string
	at    time.Time
}

// NewHandler serves /v1/ routes. Mount it on the owner's Unix listener with
// localapi.ConnContext installed; without it every request is rejected.
func NewHandler(config Config) (http.Handler, error) {
	mux, err := newMux(config, false)
	if err != nil {
		return nil, err
	}
	return guard(limitBody(mux)), nil
}

// NewGatewayHandler serves the same /v1/ routes without the Unix peer and
// browser checks. The caller (internal/webgateway) authenticates every request.
// Routes that name host paths answer 403: a network client has no host paths.
func NewGatewayHandler(config Config) (http.Handler, error) {
	mux, err := newMux(config, true)
	if err != nil {
		return nil, err
	}
	return limitBody(mux), nil
}

func newMux(config Config, network bool) (*http.ServeMux, error) {
	if config.Host == nil || config.Host.Engine == nil || config.Host.Engine.Store == nil || config.Hub == nil || config.Instance == "" || strings.Contains(config.Instance, ":") {
		return nil, errors.New("localapi: Host with Engine and Store, Hub and a colon-free Instance are required")
	}
	if config.ProfileID == "" {
		config.ProfileID = localapi.DefaultProfile
	}
	s := &server{Config: config, Engine: config.Host.Engine, home: config.Host.Home, host: hostres.NewSampler()}
	if absolute, err := filepath.Abs(config.Host.Home); err == nil {
		if canonical, err := filepath.EvalSymlinks(absolute); err == nil {
			s.home = canonical
		}
	}
	mux := http.NewServeMux()
	routes := map[string]handler{
		"GET /v1/info":           s.info,
		"GET /v1/profiles":       s.profiles,
		"GET /v1/models":         s.models,
		"GET /v1/events":         s.events,
		"GET /v1/host/resources": s.hostResources,
	}
	for pattern, handle := range signInRoutes(config.SignIn, network) {
		routes[pattern] = handle
	}
	scoped := map[string]handler{
		"GET /conversations":                           s.conversations,
		"GET /conversations/{id}/snapshot":             s.snapshot,
		"GET /conversations/{id}/history":              s.history,
		"GET /conversations/{id}/chat":                 s.chat,
		"POST /conversations/{id}/seen":                s.seen,
		"GET /conversations/{id}/seen":                 s.itemSeen,
		"GET /conversations/{id}/work":                 s.work,
		"GET /conversations/{id}/settled":              s.settled,
		"GET /conversations/{id}/shells":               s.shells,
		"GET /conversations/{id}/shells/{shell}/tail":  s.shellTail,
		"GET /conversations/{id}/kernel":               s.kernel,
		"GET /conversations/{id}/timings":              s.timings,
		"GET /conversations/{id}/timings/{run}/events": s.runEvents,
		"GET /conversations/{id}/model":                s.model,
		"GET /jobs":                                    s.jobs,
		"GET /memory/tree":                             s.memoryTree,
		"GET /memory/file":                             s.memoryFile,
		"GET /memory/stats":                            s.memoryStats,
		"GET /memory/history":                          s.memoryHistory,
		"GET /memory/version":                          s.memoryVersion,
		"POST /commands":                               s.command,
		"GET /commands/{request}":                      s.receipt,
		"GET /resident":                                s.resident,
		"POST /resident/mode":                          s.residentMode,
		"GET /instructions":                            s.ownerInstructions,
		"POST /instructions":                           s.saveOwnerInstructions,
		"GET /resident/settings":                       s.residentSettings,
		"POST /resident/settings":                      s.updateResidentSettings,
		"POST /resident/heartbeat":                     s.residentHeartbeat,
		"GET /resident/inspection":                     s.residentInspection,

		"GET /conversations/{id}/messages/{mid}/content": s.content,
		"GET /conversations/{id}/runtime":                s.runtime,
		"GET /conversations/{id}/context":                s.contextState,
		"GET /native-tools":                              s.nativeTools,
		"GET /native-tools/connectors":                   s.nativeConnectors,
		"GET /skills":                                    s.skills,
		"GET /skills/{name}":                             s.skill,
		"GET /mcp/connections":                           s.mcpConnections,
		"GET /mcp/connections/{connection}/tools":        s.mcpTools,
		"POST /mcp/switch":                               s.mcpSwitch,

		"GET /models/context":                                             s.contextSizes,
		"POST /models/context":                                            s.setContextSize,
		"GET /work":                                                       s.profileWork,
		"GET /shells":                                                     s.profileShells,
		"POST /conversations/{id}/attachments":                            s.stageAttachment,
		"GET /conversations/{id}/attachments/{aid}":                       s.stagedAttachment,
		"POST /conversations/{id}/attachments/path":                       s.stageAttachmentPath,
		"DELETE /conversations/{id}/attachments/{aid}":                    s.deleteStaged,
		"GET /conversations/{id}/attachments/{aid}/path":                  s.stagedPath,
		"GET /conversations/{id}/messages/{mid}/attachments/{index}/path": s.messageFilePath,

		"GET /jobs/{id}/occurrences": s.occurrences,
		"POST /pins/import":          s.importPins,
		"GET /reminders":             s.reminders,
		"GET /search":                s.search,
		"GET /memory/search":         s.memorySearch,

		"GET /conversations/{id}/messages/{mid}/attachments/{index}": s.attachment,
		"GET /artifacts/{aid}": s.artifact,

		"GET /boards":                 s.boards,
		"GET /boards/{scope}":         s.board,
		"GET /boards/{scope}/data":    s.boardData,
		"POST /boards/{scope}/pin":    s.boardPin,
		"POST /boards/{scope}/state":  s.boardState,
		"POST /boards/{scope}/action": s.boardAction,
		"POST /boards/{scope}/access": s.boardAccess,
		"POST /boards/{scope}/files":  s.boardFiles,
		"GET /boards/{scope}/media":   s.boardMedia,
		"POST /boards/{scope}/media":  s.createBoardPicture,
	}
	for pattern, handle := range s.voiceRoutes() {
		scoped[pattern] = handle
	}
	for pattern, handle := range s.liveRoutes(network) {
		scoped[pattern] = handle
	}
	if !network {
		scoped["GET /conversations/{id}/runs/{run}/notification-preview"] = s.notificationPreview
	}
	for pattern, handle := range scoped {
		method, path, _ := strings.Cut(pattern, " ")
		if network && hostPathRoutes[pattern] {
			handle = func(http.ResponseWriter, *http.Request) error {
				return apiError(http.StatusForbidden, localapi.CodeForbidden, "host paths are available on the local socket only")
			}
		}
		routes[method+" /v1/profiles/{profile}"+path] = s.inProfile(handle)
	}
	for pattern, handle := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handle(w, r); err != nil {
				writeError(w, err)
			}
		})
	}
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, apiError(http.StatusNotFound, localapi.CodeNotFound, "unknown local API route"))
	})
	return mux, nil
}

type handler = func(http.ResponseWriter, *http.Request) error

// hostPathRoutes stage or resolve files by host path; the gateway refuses them.
var hostPathRoutes = map[string]bool{
	"POST /conversations/{id}/attachments/path":                       true,
	"GET /conversations/{id}/attachments/{aid}/path":                  true,
	"GET /conversations/{id}/messages/{mid}/attachments/{index}/path": true,
}

// inProfile admits only the one profile this handler serves.
func (s *server) inProfile(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if r.PathValue("profile") != s.ProfileID {
			return notFound("profile")
		}
		return next(w, r)
	}
}

// guard rejects unverified peers and browser-originated requests before routing.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := localapi.PeerError(r.Context()); err != nil {
			writeError(w, apiError(http.StatusForbidden, localapi.CodeForbidden, "peer is not verified as the owner: "+err.Error()))
			return
		}
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			writeError(w, apiError(http.StatusForbidden, localapi.CodeForbidden, "browser requests are not accepted"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitBody bounds request bodies; only the attachment upload gets the larger bound.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := limits.MaxBodyBytes
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments") {
			limit = maxAttachmentBody
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/state") && strings.Contains(r.URL.Path, "/boards/") {
			limit = engine.MaxBoardStateBytes + 16<<10
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/files") && strings.Contains(r.URL.Path, "/boards/") {
			limit = engine.MaxBoardFilesBody
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/media") && strings.Contains(r.URL.Path, "/boards/") {
			limit = boardfiles.MaxNewPictureBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, int64(limit))
		next.ServeHTTP(w, r)
	})
}

// HTTPError is a structured rejection. Adapters return it to choose the code.
type HTTPError struct {
	Status int
	Body   localapi.Error
}

func (e *HTTPError) Error() string { return e.Body.Code + ": " + e.Body.Message }

func apiError(status int, code, message string) *HTTPError {
	return &HTTPError{Status: status, Body: localapi.Error{Code: code, Message: message, Retryable: status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable}}
}

func writeError(w http.ResponseWriter, err error) {
	var apiErr *HTTPError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &apiErr):
	case errors.As(err, &tooLarge):
		apiErr = apiError(http.StatusRequestEntityTooLarge, localapi.CodeTooLarge, "request body exceeds limit")
	case errors.Is(err, os.ErrNotExist):
		apiErr = apiError(http.StatusNotFound, localapi.CodeNotFound, "not found")
	case errors.Is(err, context.Canceled):
		return
	default:
		// Internal error text may contain paths or provider details; keep it in logs only.
		apiErr = apiError(http.StatusInternalServerError, "internal", "internal error")
		fmt.Fprintf(os.Stderr, "local API: %v\n", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(apiErr.Status)
	json.NewEncoder(w).Encode(apiErr.Body)
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, err = w.Write(append(data, '\n'))
	return err
}

// decodeStrict reads exactly one JSON value with no unknown fields.
func decodeStrict(r io.Reader, out any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, "invalid JSON: "+err.Error())
	}
	if decoder.More() {
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, "trailing data after JSON value")
	}
	return nil
}

func invalid(format string, args ...any) *HTTPError {
	return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, fmt.Sprintf(format, args...))
}
