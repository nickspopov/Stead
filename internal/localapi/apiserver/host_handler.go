package apiserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/profiles"
)

// HostConfig wires the handler of a host serving several profiles.
type HostConfig struct {
	// Profiles lists every profile under the root, in display order.
	Profiles func() []localapi.Profile
	// Handler returns a profile's handler (nil unless running) and its
	// lifecycle state; known is false for an id that is not a profile.
	// network selects the NewGatewayHandler variant.
	Handler func(id string, network bool) (handler http.Handler, state string, known bool)
	// Primary serves the daemon-wide routes other than /v1/profiles and
	// /v1/events (/v1/info, /v1/models, /v1/host/resources); nil when no profile runs.
	Primary func(network bool) http.Handler
	// Lifecycle creates, renames, archives, starts and stops profiles.
	Lifecycle Lifecycle
	// Sources lists the event hubs of the running profiles for the merged /v1/events.
	Sources func() []EventSource
	// Changed returns a channel closed at the next change of Profiles() or Sources().
	Changed func() <-chan struct{}
	// SignIn is the login shared by the profiles; it works while none runs.
	SignIn SignIn
	// Phones pairs the host's iPhone.
	Phones Phones
}

// Lifecycle is the host's profile management. Errors wrap profiles.Err*.
type Lifecycle interface {
	Create(ctx context.Context, request localapi.ProfileCreateRequest) (localapi.Profile, error)
	Rename(id, name string) (localapi.Profile, error)
	Archive(id string) (string, error)
	// Start reports started=false when the profile was already starting or running.
	Start(id string) (profile localapi.Profile, started bool, err error)
	// Stop waits for the profile to stop and keeps it stopped across host restarts.
	Stop(id string) (localapi.Profile, error)
	Restart(id string) (localapi.Profile, error)
}

// NewHostHandler dispatches /v1/profiles/{profile}/... to that profile's
// handler (NewHandler with Config.ProfileID), serves the profile list and
// lifecycle and the merged event stream itself. Mount it on the root owner's
// Unix listener with localapi.ConnContext.
func NewHostHandler(config HostConfig) http.Handler {
	return guard(newHostMux(config, false))
}

// NewHostGatewayHandler is NewHostHandler without the Unix peer and browser
// checks, for internal/webgateway, which authenticates every request.
func NewHostGatewayHandler(config HostConfig) http.Handler {
	return newHostMux(config, true)
}

const maxLifecycleBody = 16 << 10

func newHostMux(config HostConfig, network bool) *http.ServeMux {
	mux := http.NewServeMux()
	handle := func(pattern string, h handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxLifecycleBody)
			if err := h(w, r); err != nil {
				writeError(w, lifecycleError(err))
			}
		})
	}
	handle("GET /v1/profiles", func(w http.ResponseWriter, r *http.Request) error {
		return writeJSON(w, http.StatusOK, localapi.ProfileList{Profiles: config.Profiles()})
	})
	handle("GET /v1/profiles/{profile}", func(w http.ResponseWriter, r *http.Request) error {
		for _, p := range config.Profiles() {
			if p.ID == r.PathValue("profile") {
				return writeJSON(w, http.StatusOK, p)
			}
		}
		return notFound("profile")
	})
	handle("POST /v1/profiles", func(w http.ResponseWriter, r *http.Request) error {
		var request localapi.ProfileCreateRequest
		if err := decodeStrict(r.Body, &request); err != nil {
			return err
		}
		p, err := config.Lifecycle.Create(r.Context(), request)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusCreated, p)
	})
	handle("PATCH /v1/profiles/{profile}", func(w http.ResponseWriter, r *http.Request) error {
		var request localapi.ProfileRenameRequest
		if err := decodeStrict(r.Body, &request); err != nil {
			return err
		}
		p, err := config.Lifecycle.Rename(r.PathValue("profile"), request.Name)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, p)
	})
	handle("DELETE /v1/profiles/{profile}", func(w http.ResponseWriter, r *http.Request) error {
		id := r.PathValue("profile")
		archive, err := config.Lifecycle.Archive(id)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, localapi.ProfileArchive{ID: id, Archive: archive})
	})
	handle("POST /v1/profiles/{profile}/start", func(w http.ResponseWriter, r *http.Request) error {
		p, started, err := config.Lifecycle.Start(r.PathValue("profile"))
		if err != nil {
			return err
		}
		status := http.StatusOK
		if started {
			status = http.StatusAccepted
		}
		return writeJSON(w, status, p)
	})
	handle("POST /v1/profiles/{profile}/stop", func(w http.ResponseWriter, r *http.Request) error {
		p, err := config.Lifecycle.Stop(r.PathValue("profile"))
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, p)
	})
	handle("POST /v1/profiles/{profile}/restart", func(w http.ResponseWriter, r *http.Request) error {
		p, err := config.Lifecycle.Restart(r.PathValue("profile"))
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusAccepted, p)
	})
	for pattern, h := range signInRoutes(config.SignIn, network) {
		handle(pattern, h)
	}
	if !network && config.Phones != nil {
		for pattern, h := range phoneRoutes(config.Phones) {
			handle(pattern, h)
		}
	}
	handle("GET /v1/events", func(w http.ResponseWriter, r *http.Request) error {
		return hostEvents(config, w, r)
	})
	mux.HandleFunc("/v1/profiles/{profile}", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, apiError(http.StatusNotFound, localapi.CodeNotFound, "unknown local API route"))
	})
	mux.HandleFunc("/v1/profiles/{profile}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		handler, state, known := config.Handler(r.PathValue("profile"), network)
		switch {
		case !known:
			writeError(w, notFound("profile"))
		case handler != nil:
			handler.ServeHTTP(w, r)
		case state == "starting":
			writeError(w, apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, "profile is starting"))
		default:
			writeError(w, apiError(http.StatusConflict, localapi.CodeProfileUnavailable, "profile is "+state))
		}
	})
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		handler := config.Primary(network)
		if handler == nil {
			writeError(w, apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, "no profile is running"))
			return
		}
		handler.ServeHTTP(w, r)
	})
	return mux
}

// lifecycleError maps profiles errors to API errors; the message is the
// error text, which names ids and rules, never host paths.
func lifecycleError(err error) error {
	switch {
	case errors.Is(err, profiles.ErrInvalid):
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, err.Error())
	case errors.Is(err, profiles.ErrNotFound):
		return apiError(http.StatusNotFound, localapi.CodeNotFound, err.Error())
	case errors.Is(err, profiles.ErrExists), errors.Is(err, profiles.ErrDefault), errors.Is(err, profiles.ErrRunning):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	}
	return err
}
