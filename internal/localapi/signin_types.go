package localapi

import "time"

// States of SignIn. Starting, waiting and saving are an active login.
const (
	SignInIdle     = "idle"
	SignInStarting = "starting"
	SignInWaiting  = "waiting" // for the owner in the browser
	SignInSaving   = "saving"
	SignInDone     = "done"
	SignInFailed   = "failed"
)

// ReasonSignIn is Error.Details["reason"] when a command needs a model whose
// provider has no usable sign-in.
const ReasonSignIn = "sign_in"

// SignIn is GET /v1/signin: the host's one subscription login, running or last,
// and what is stored for every agent of the host. It is served on the owner's
// Unix socket only, kept in memory and never an event. The address of the login
// and the credential are not part of it.
type SignIn struct {
	ID       string `json:"id,omitempty"`
	Provider string `json:"provider,omitempty"` // model provider: anthropic or openai-codex
	State    string `json:"state"`
	// Reason of a failed login: cancelled, timeout, exists (a login is stored
	// and Replace was not set), busy, storage, browser or failed.
	Reason string `json:"reason,omitempty"`
	// Code is what the owner enters in the browser, for ChatGPT only.
	Code       string     `json:"code,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Providers is empty when the login storage cannot be read.
	Providers []SignInProvider `json:"providers"`
}

// SignInProvider tells whether a provider can be used; it does not prove that
// the stored login still works.
type SignInProvider struct {
	Provider string `json:"provider"`
	Stored   bool   `json:"stored"` // a subscription login is stored
	Usable   bool   `json:"usable"` // stored, or the host has an API key
	Model    string `json:"model"`  // the model to start with
}

// SignInRequest is POST /v1/signin. Replace allows to replace a stored login.
type SignInRequest struct {
	Provider string `json:"provider"`
	Replace  bool   `json:"replace,omitempty"`
}
