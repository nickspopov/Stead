package apiserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func damagedInstructionsError() error {
	e := apiError(http.StatusInternalServerError, "internal", "owner instructions are unreadable")
	e.Body.Details = map[string]string{"reason": localapi.ReasonDamaged}
	return e
}

// hasLoneSurrogate reports whether raw JSON contains an unpaired UTF-16 surrogate
// escape (\uD800..\uDFFF) inside a string literal.
func hasLoneSurrogate(raw []byte) bool {
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inStr {
			if c == '"' {
				inStr = true
			}
			continue
		}
		if c == '"' {
			inStr = false
			continue
		}
		if c != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return false
		}
		if raw[i] != 'u' || i+4 >= len(raw) {
			continue
		}
		v, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			continue
		}
		i += 4
		switch {
		case v >= 0xD800 && v <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return true
			}
			lo, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || lo < 0xDC00 || lo > 0xDFFF {
				return true
			}
			i += 6
		case v >= 0xDC00 && v <= 0xDFFF:
			return true
		}
	}
	return false
}

func decodeOwnerInstructionsRequest(body io.Reader) (string, *string, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", nil, err
	}
	if !utf8.Valid(raw) {
		return "", nil, invalid("request body must be valid UTF-8")
	}
	if hasLoneSurrogate(raw) {
		return "", nil, invalid("request body must not contain lone UTF-16 surrogates")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return "", nil, invalid("request body must be a JSON object")
	}
	var text string
	var base *string
	var seenText, seenBase bool
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", nil, invalid("invalid JSON object: %v", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return "", nil, invalid("invalid JSON object key")
		}
		switch key {
		case "text":
			if seenText {
				return "", nil, invalid("duplicate field %q", key)
			}
			seenText = true
			var v *string
			if err := dec.Decode(&v); err != nil || v == nil {
				return "", nil, invalid("text must be a string")
			}
			text = *v
		case "base":
			if seenBase {
				return "", nil, invalid("duplicate field %q", key)
			}
			seenBase = true
			var v *string
			if err := dec.Decode(&v); err != nil {
				return "", nil, invalid("base must be a string or null")
			}
			base = v
		default:
			return "", nil, invalid("unknown field %q", key)
		}
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('}') {
		return "", nil, invalid("expected end of JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", nil, invalid("unexpected trailing data")
	}
	if !seenText || !seenBase {
		return "", nil, invalid("both text and base are required")
	}
	return text, base, nil
}

func (s *server) ownerInstructions(w http.ResponseWriter, r *http.Request) error {
	text, err := s.Engine.OwnerInstructions(r.Context())
	if err != nil {
		if errors.Is(err, store.ErrOwnerInstructionsUnreadable) {
			return damagedInstructionsError()
		}
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.OwnerInstructionsView{Text: text})
}

func (s *server) saveOwnerInstructions(w http.ResponseWriter, r *http.Request) error {
	text, base, err := decodeOwnerInstructionsRequest(r.Body)
	if err != nil {
		return err
	}
	saved, err := s.Engine.SetOwnerInstructions(r.Context(), base, text)
	switch {
	case errors.Is(err, store.ErrOwnerInstructionsConflict):
		return apiError(http.StatusConflict, localapi.CodeConflict, "owner instructions changed elsewhere")
	case errors.Is(err, store.ErrInvalidState):
		return invalid("%v", err)
	case errors.Is(err, store.ErrOwnerInstructionsUnreadable):
		return damagedInstructionsError()
	case err != nil:
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.OwnerInstructionsView{Text: saved})
}
