package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
)

// SignIn runs the host's subscription login.
type SignIn interface {
	State() localapi.SignIn
	Start(provider string, replace bool) (localapi.SignIn, error)
	// Cancel and Open (the browser again) name the login they mean.
	Cancel(id string) (localapi.SignIn, error)
	Open(id string) (localapi.SignIn, error)
}

var (
	ErrSignInProvider = errors.New("provider must be anthropic or openai-codex")
	ErrSignInRunning  = errors.New("another sign-in is running")
	ErrSignInNotFound = errors.New("this sign-in is not running")
)

// signInRoutes are the sign-in routes; nil without a SignIn. A network client
// cannot start or see a login: it changes the account of every agent, and its
// browser part happens on the host's own desktop.
func signInRoutes(s SignIn, network bool) map[string]handler {
	if s == nil {
		return nil
	}
	reply := func(w http.ResponseWriter, state localapi.SignIn, err error) error {
		switch {
		case errors.Is(err, ErrSignInProvider):
			return invalid("%s", err)
		case errors.Is(err, ErrSignInRunning):
			return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
		case errors.Is(err, ErrSignInNotFound):
			return apiError(http.StatusNotFound, localapi.CodeNotFound, err.Error())
		case err != nil:
			return err
		}
		return writeJSON(w, http.StatusOK, state)
	}
	routes := map[string]handler{
		"GET /v1/signin": func(w http.ResponseWriter, r *http.Request) error { return reply(w, s.State(), nil) },
		"POST /v1/signin": func(w http.ResponseWriter, r *http.Request) error {
			var request localapi.SignInRequest
			if err := decodeStrict(r.Body, &request); err != nil {
				return err
			}
			state, err := s.Start(request.Provider, request.Replace)
			return reply(w, state, err)
		},
		"POST /v1/signin/{id}/cancel": func(w http.ResponseWriter, r *http.Request) error {
			state, err := s.Cancel(r.PathValue("id"))
			return reply(w, state, err)
		},
		"POST /v1/signin/{id}/open": func(w http.ResponseWriter, r *http.Request) error {
			state, err := s.Open(r.PathValue("id"))
			return reply(w, state, err)
		},
	}
	if network {
		for pattern := range routes {
			routes[pattern] = func(http.ResponseWriter, *http.Request) error {
				return apiError(http.StatusForbidden, localapi.CodeForbidden, "sign in from the desktop app or a terminal on the computer that runs Stead")
			}
		}
	}
	return routes
}
