package mcp

import (
	"errors"
	"net/http"
	"time"
)

// Token requests never follow redirects, including same-origin 307/308. OAuth
// code/verifier and refresh-token form bodies must reach only their endpoint.
func tokenHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// SDK authorization uses one client for discovery, registration and exchange.
// Permit guarded GET-only discovery redirects; never redirect a POST or carry a
// token/registration form body to another endpoint.
func loginHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		for _, previous := range via {
			if previous.Method != http.MethodGet {
				return http.ErrUseLastResponse
			}
		}
		if req.Method != http.MethodGet {
			return http.ErrUseLastResponse
		}
		if len(via) > 5 || !safeURL(req.URL.String()) {
			return errors.New("unsafe OAuth discovery redirect")
		}
		return nil
	}}
}
