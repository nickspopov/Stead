package phonegateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// signPrefix is part of the protocol: the phone signs it with the pin, its id and the challenge.
const signPrefix = "Stead LAN probe v1\n"

const maxPairingBody = 4 << 10

type reply struct {
	Status   string `json:"status,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
	Protocol int    `json:"protocol,omitempty"`
	Session  string `json:"session,omitempty"`
}

// failure is a status code of the pairing routes with its fixed text.
type failure int

const (
	errInvalid      failure = http.StatusBadRequest
	errUnauthorized failure = http.StatusUnauthorized
	errDenied       failure = http.StatusForbidden
	errPending      failure = http.StatusConflict
	errExpired      failure = http.StatusGone
	errUnavailable  failure = http.StatusServiceUnavailable
)

func (f failure) Error() string {
	return map[failure]string{errInvalid: "invalid", errUnauthorized: "unauthorized", errDenied: "denied",
		errPending: "pending", errExpired: "expired", errUnavailable: "unavailable"}[f]
}

// ServeHTTP routes by hand: http.ServeMux answers unclean paths with redirects.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		s.serveAPI(w, r)
		return
	}
	answer, err := s.serveProtocol(w, r)
	code := http.StatusOK
	if err != nil {
		f := errUnavailable
		errors.As(err, &f)
		code, answer = int(f), reply{Status: f.Error()}
	}
	writeJSON(w, code, answer)
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(value)
}

func (s *Service) serveProtocol(w http.ResponseWriter, r *http.Request) (reply, error) {
	if r.Method == http.MethodGet && r.URL.Path == "/session" {
		if s.authorize(r) == nil {
			return reply{}, errUnauthorized
		}
		return reply{Status: "active"}, nil
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || err != nil || media != "application/json" {
		return reply{}, errInvalid
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPairingBody))
	if err != nil {
		return reply{}, errInvalid
	}
	switch r.URL.Path {
	case "/pair":
		return s.acceptScan(body)
	case "/challenge":
		return s.challenge(body)
	case "/verify":
		return s.verify(body)
	}
	return reply{}, errInvalid
}

// acceptScan binds the invitation to the first phone that presents it. That
// phone may repeat the request while it waits.
func (s *Service) acceptScan(body []byte) (reply, error) {
	var in struct{ Invite, Key string }
	if err := parse(body, &in); err != nil {
		return reply{}, err
	}
	invite, err := decode(in.Invite, 32)
	if err != nil {
		return reply{}, err
	}
	raw, err := decode(in.Key, 65)
	if err != nil {
		return reply{}, err
	}
	phone, err := newDevice(raw)
	if err != nil {
		return reply{}, errInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	p := s.pairing
	switch {
	case s.closed():
		return reply{}, errUnavailable
	case p == nil && s.trust != nil && s.trust.id == phone.id:
		return reply{Status: "pending"}, nil // approved before it heard the answer; it checks next
	case p == nil && s.trust != nil:
		return reply{}, errExpired
	case p == nil || !equal(invite, p.invite) || p.phone != nil && p.phone.id != phone.id:
		return reply{}, errDenied
	}
	if p.phone == nil {
		p.phone, p.expires = &phone, s.now().Add(scanLife)
	}
	return reply{Status: "pending"}, nil
}

// admit checks that id is the approved phone. mu must be held.
func (s *Service) admit(id []byte) error {
	s.expire()
	if s.closed() {
		return errUnavailable
	}
	if s.trust != nil && equal(id, s.trust.id[:]) {
		return nil
	}
	if p := s.pairing; p != nil && p.phone != nil && equal(id, p.phone.id[:]) {
		return errPending
	}
	return errDenied
}

func (s *Service) challenge(body []byte) (reply, error) {
	var in struct{ ID string }
	if err := parse(body, &in); err != nil {
		return reply{}, err
	}
	id, err := decode(in.ID, 32)
	if err != nil {
		return reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admit(id); err != nil {
		return reply{}, err
	}
	s.nonce, s.nonceExpiry = random32(), s.now().Add(nonceLife)
	return reply{Nonce: encode(s.nonce)}, nil
}

func (s *Service) verify(body []byte) (reply, error) {
	var in struct{ ID, Nonce, Signature string }
	if err := parse(body, &in); err != nil {
		return reply{}, err
	}
	id, err := decode(in.ID, 32)
	if err != nil {
		return reply{}, err
	}
	nonce, err := decode(in.Nonce, 32)
	if err != nil {
		return reply{}, err
	}
	signature, err := decode(in.Signature, -1)
	if err != nil {
		return reply{}, err
	}
	ready := s.Ready() // takes locks of the host, so not under mu

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admit(id); err != nil {
		return reply{}, err
	}
	// A challenge is used up, whether or not the signature is good.
	expected := s.nonce
	s.nonce = nil
	if expected == nil || !equal(nonce, expected) || !s.now().Before(s.nonceExpiry) {
		return reply{}, errExpired
	}
	digest := sha256.Sum256(bytes.Join([][]byte{[]byte(signPrefix), s.trust.pin[:], id, nonce}, nil))
	if !ecdsa.VerifyASN1(s.trust.key, digest[:], signature) {
		return reply{}, errDenied
	}
	if !ready {
		return reply{}, errUnavailable
	}
	return reply{Status: "verified", Protocol: localapi.ProtocolVersion, Session: s.startSession()}, nil
}

// session is the bearer session of the verified phone. It exists in memory
// only; ctx ends on expiry, replacement, revocation and shutdown.
type session struct {
	token   []byte
	expires time.Time
	ctx     context.Context
	end     context.CancelFunc
}

// startSession replaces the active session. mu must be held.
func (s *Service) startSession() string {
	s.endSession()
	n := &session{token: random32(), expires: s.now().Add(sessionLife)}
	n.ctx, n.end = context.WithCancel(s.ctx)
	s.session = n
	go s.expireDuring(n.ctx.Done())
	return encode(n.token)
}

// endSession cancels the session's open requests. mu must be held.
func (s *Service) endSession() {
	if s.session != nil {
		s.session.end()
		s.session = nil
	}
}

// authorize returns the active session when r carries its token, else nil.
func (s *Service) authorize(r *http.Request) *session {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return nil
	}
	bearer, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok {
		return nil
	}
	token, err := decode(bearer, 32)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	if s.session == nil || !equal(token, s.session.token) {
		return nil
	}
	return s.session
}

func parse(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil {
		return errInvalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errInvalid
	}
	return nil
}

func encode(raw []byte) string { return base64.StdEncoding.EncodeToString(raw) }

// decode accepts only canonical padded base64 (the standard decoder skips line
// breaks); size -1 means any length but zero.
func decode(text string, size int) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil || encode(raw) != text || len(raw) == 0 || size >= 0 && len(raw) != size {
		return nil, errInvalid
	}
	return raw, nil
}
