// Package webgateway is the daemon's optional HTTP listener: the local API v2
// and the built web page, behind per-device bearer tokens.
package webgateway

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// TokensFile holds the SHA-256 of every device token and of its browser
// sessions, never a secret itself.
const TokensFile = "web-tokens.json"

// Prefixes make a leaked secret recognisable in logs and secret scanners.
const (
	tokenPrefix   = "steadw_"
	sessionPrefix = "steads_"
)

// maxSessions bounds the browser sign-ins kept per device; the oldest go first.
const maxSessions = 20

// sessionTTL ends a browser session unused this long; use slides it forward,
// at most one file write per session per sessionTouch.
const (
	sessionTTL   = 30 * 24 * time.Hour
	sessionTouch = 24 * time.Hour
)

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Token is one device: its name, the hex SHA-256 of its secret, when it was
// made, and the browser sessions signed in with it.
type Token struct {
	Name     string    `json:"name"`
	SHA256   string    `json:"sha256"`
	Created  time.Time `json:"created_at"`
	Sessions []Session `json:"sessions,omitempty"`
}

// Session is one browser sign-in: the hex SHA-256 of its cookie value and when it was last used.
type Session struct {
	SHA256 string    `json:"sha256"`
	Used   time.Time `json:"used_at"`
}

// errUnchanged makes update skip the write: nothing matched.
var errUnchanged = errors.New("unchanged")

func tokensPath(home string) string { return filepath.Join(home, TokensFile) }

// ListTokens reads the device list; a home without the file has no devices.
func ListTokens(home string) ([]Token, error) {
	data, err := os.ReadFile(tokensPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tokens []Token
	if err := json.Unmarshal(data, &tokens); err != nil {
		return nil, fmt.Errorf("%s: %w", TokensFile, err)
	}
	return tokens, nil
}

// update runs one read-modify-write of the token file under an exclusive
// lock, so concurrent CLI calls and sign-ins never write back a revoked hash.
func update(home string, change func([]Token) ([]Token, error)) error {
	unlock, err := lockTokens(home)
	if err != nil {
		return err
	}
	defer unlock()
	tokens, err := ListTokens(home)
	if err != nil {
		return err
	}
	if tokens, err = change(tokens); errors.Is(err, errUnchanged) {
		return nil
	} else if err != nil {
		return err
	}
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(home, ".web-tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), tokensPath(home))
}

func secret(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateToken adds a device and returns its secret; only the hash is stored.
func CreateToken(home, name string) (string, error) {
	if !validName.MatchString(name) {
		return "", fmt.Errorf("token name %q: use 1-64 letters, digits, dot, dash or underscore", name)
	}
	token, err := secret(tokenPrefix)
	if err != nil {
		return "", err
	}
	return token, update(home, func(tokens []Token) ([]Token, error) {
		if slices.ContainsFunc(tokens, func(t Token) bool { return t.Name == name }) {
			return nil, fmt.Errorf("token %q already exists; revoke it first", name)
		}
		return append(tokens, Token{Name: name, SHA256: hash(token), Created: time.Now().UTC().Truncate(time.Second)}), nil
	})
}

// RevokeToken removes a device and its browser sessions. New requests fail at
// once; open event streams end at the gateway's next recheck.
func RevokeToken(home, name string) error {
	return update(home, func(tokens []Token) ([]Token, error) {
		kept := slices.DeleteFunc(slices.Clone(tokens), func(t Token) bool { return t.Name == name })
		if len(kept) == len(tokens) {
			return nil, fmt.Errorf("no token named %q", name)
		}
		return kept, nil
	})
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// find returns the device of a token or a live session secret, or "". The
// file is read on every call, so a revoke applies without a restart; every
// hash is compared in constant time. A session used again after sessionTouch
// has its expiry moved forward.
func find(home, secret string, session bool) (string, error) {
	if secret == "" {
		return "", nil
	}
	tokens, err := ListTokens(home)
	if err != nil {
		return "", err
	}
	presented, device, stale := hash(secret), "", false
	now := time.Now()
	for _, t := range tokens {
		if !session && equal(presented, t.SHA256) {
			device = t.Name
		}
		for _, s := range t.Sessions {
			if session && equal(presented, s.SHA256) && now.Sub(s.Used) < sessionTTL {
				device, stale = t.Name, now.Sub(s.Used) >= sessionTouch
			}
		}
	}
	if stale {
		err = update(home, func(tokens []Token) ([]Token, error) {
			for i := range tokens {
				for j := range tokens[i].Sessions {
					if equal(presented, tokens[i].Sessions[j].SHA256) {
						tokens[i].Sessions[j].Used = now.UTC().Truncate(time.Second)
					}
				}
			}
			return tokens, nil
		})
	}
	return device, err
}

// newSession signs a browser in with token and returns the session secret
// for its cookie, or "" when the token is not valid. A wrong token writes nothing.
func newSession(home, token string) (string, error) {
	if device, err := find(home, token, false); device == "" || err != nil {
		return "", err
	}
	session, err := secret(sessionPrefix)
	if err != nil {
		return "", err
	}
	found := false
	err = update(home, func(tokens []Token) ([]Token, error) {
		now := time.Now().UTC().Truncate(time.Second)
		for i := range tokens {
			if equal(hash(token), tokens[i].SHA256) {
				found = true
				kept := slices.DeleteFunc(tokens[i].Sessions, func(s Session) bool { return now.Sub(s.Used) >= sessionTTL })
				kept = append(kept, Session{SHA256: hash(session), Used: now})
				tokens[i].Sessions = kept[max(0, len(kept)-maxSessions):]
			}
		}
		if !found {
			return nil, errUnchanged
		}
		return tokens, nil
	})
	if err != nil || !found {
		return "", err
	}
	return session, nil
}

// endSession forgets one browser session (sign out); an unknown one writes nothing.
func endSession(home, session string) error {
	if device, err := find(home, session, true); device == "" || err != nil {
		return err
	}
	return update(home, func(tokens []Token) ([]Token, error) {
		for i := range tokens {
			tokens[i].Sessions = slices.DeleteFunc(tokens[i].Sessions, func(s Session) bool { return equal(s.SHA256, hash(session)) })
		}
		return tokens, nil
	})
}
