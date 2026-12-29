package phonegateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
)

// refusal has the shape of the local API's errors. Details["reason"] tells a
// refusal of this gateway from one of the API behind it.
type refusal struct {
	status int
	body   localapi.Error
}

func (r *refusal) Error() string { return r.body.Code }

func forbidden(reason, message string) *refusal {
	return &refusal{http.StatusForbidden, localapi.Error{Code: localapi.CodeForbidden, Message: message, Details: map[string]string{"reason": reason}}}
}

var (
	errRoute      = forbidden("route_not_allowed", "this is not available on the phone")
	errVoice      = forbidden("voice_disabled", "voice calls are not available on the phone")
	errCommand    = forbidden("command_not_allowed", "this command is not available on the phone")
	errModel      = forbidden("model_not_allowed", "choose a model on the computer that runs Stead")
	errLocalOnly  = forbidden("local_only", "this is available only on the computer that runs Stead")
	errBadRequest = &refusal{http.StatusBadRequest, localapi.Error{Code: localapi.CodeInvalidRequest, Message: "invalid request"}}
	errTooLarge   = &refusal{http.StatusRequestEntityTooLarge, localapi.Error{Code: localapi.CodeTooLarge, Message: "request body exceeds limit"}}
	errNoSession  = &refusal{http.StatusUnauthorized, localapi.Error{Code: "unauthorized", Message: "an active session is required"}}
)

func writeRefusal(w http.ResponseWriter, r *refusal) { writeJSON(w, r.status, r.body) }

const bodyReadTimeout = 2 * time.Minute

// serveAPI passes an allowed request of the active session to the local API.
// The request ends with its session, also in the middle of a stream.
func (s *Service) serveAPI(w http.ResponseWriter, r *http.Request) {
	active := s.authorize(r)
	if active == nil {
		writeRefusal(w, errNoSession)
		return
	}
	matched, target := findRoute(r)
	if matched == nil {
		writeRefusal(w, errRoute)
		return
	}
	if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
		writeRefusal(w, errBadRequest)
		return
	}
	if matched.answer != "" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, matched.answer)
		return
	}

	// The server's timeouts are for pairing. Here a request may stream or wait
	// as long as its session lives.
	conn := http.NewResponseController(w)
	conn.SetWriteDeadline(time.Time{})
	conn.SetReadDeadline(time.Now().Add(bodyReadTimeout))
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cut := make(chan struct{})
	stop := context.AfterFunc(active.ctx, func() {
		defer close(cut)
		cancel()
		conn.SetReadDeadline(time.Now())
		conn.SetWriteDeadline(time.Now().Add(2 * time.Second)) // room for a 401
	})
	defer func() {
		if !stop() {
			<-cut // conn must not be used after this request
		}
	}()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, matched.limit))
	if err == nil {
		// A deadline that passes while the handler runs would cancel the request.
		conn.SetReadDeadline(time.Time{})
		if matched.check != nil {
			body, err = matched.check(body)
		}
	}
	if active.ctx.Err() != nil {
		err = errNoSession
	}
	if err != nil {
		known := errBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			known = errTooLarge
		}
		errors.As(err, &known)
		writeRefusal(w, known)
		return
	}

	forwarded := r.Clone(ctx)
	forwarded.URL, forwarded.RequestURI, forwarded.Host = target, target.RequestURI(), "stead"
	forwarded.Header = http.Header{}
	for _, name := range []string{"Accept", "Content-Type", "Range"} {
		if values := r.Header.Values(name); len(values) > 0 {
			forwarded.Header[name] = values
		}
	}
	forwarded.Body, forwarded.ContentLength, forwarded.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
	answer := &sessionWriter{ResponseWriter: w, session: active, header: http.Header{}}
	s.API.ServeHTTP(answer, forwarded)
	if active.ctx.Err() == nil {
		return
	}
	if !answer.started {
		writeRefusal(w, errNoSession)
		return
	}
	panic(http.ErrAbortHandler) // cut off, so that it does not look complete
}

// sessionWriter sends nothing once the session has ended. An answer that had
// not started by then becomes a 401, whatever the handler did.
type sessionWriter struct {
	http.ResponseWriter
	session *session
	header  http.Header // apart from the real one until the answer starts, so that a 401 has its own
	started bool
}

func (w *sessionWriter) Header() http.Header { return w.header }

func (w *sessionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sessionWriter) WriteHeader(status int) {
	if !w.started && w.session.ctx.Err() == nil {
		w.started = true
		maps.Copy(w.ResponseWriter.Header(), w.header)
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *sessionWriter) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if err := w.session.ctx.Err(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(data)
}

func (w *sessionWriter) FlushError() error {
	w.WriteHeader(http.StatusOK)
	if err := w.session.ctx.Err(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// match returns the decoded segments of an escaped path that has the route's
// shape. Literal segments must arrive unescaped.
func (r route) match(method, escaped string) ([]string, bool) {
	if method != r.method {
		return nil, false
	}
	want, got := strings.Split(r.path, "/"), strings.Split(escaped, "/")
	if len(want) != len(got) {
		return nil, false
	}
	for i, segment := range want {
		if !strings.HasPrefix(segment, "{") {
			if got[i] != segment {
				return nil, false
			}
			continue
		}
		value, err := url.PathUnescape(got[i])
		if err != nil || !validSegment(value) {
			return nil, false
		}
		got[i] = value
	}
	return got, true
}

func validSegment(value string) bool {
	return value != "" && value != "." && value != ".." && len(value) <= 256 && utf8.ValidString(value) &&
		!strings.ContainsAny(value, `/\`) && !strings.ContainsFunc(value, unicode.IsControl)
}

func findRoute(r *http.Request) (*route, *url.URL) {
	for i := range routes {
		segments, ok := routes[i].match(r.Method, r.URL.EscapedPath())
		if !ok {
			continue
		}
		escaped := make([]string, len(segments))
		for i, segment := range segments {
			escaped[i] = url.PathEscape(segment)
		}
		return &routes[i], &url.URL{Path: strings.Join(segments, "/"), RawPath: strings.Join(escaped, "/"), RawQuery: r.URL.RawQuery}
	}
	return nil, nil
}

// compact encodes without HTML escapes, which could push text over the API's body limit.
func compact(value any) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.Encode(value)
	return out.Bytes()
}
