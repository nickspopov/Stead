package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// mediaHandler serves image attachments and artifacts to the page as
// /media/{generation}/{profile}/conversations/{conv}/messages/{mid}/attachments/{index}
// (sent images and files), staged composer files as
// /media/{generation}/{profile}/conversations/{conv}/attachments/{id}
// and /media/{generation}/{profile}/artifacts/{aid}, and passes on the media of
// a board's folder (boardMedia). Wails hands it every
// request the embedded assets miss. It only forwards to the daemon's byte
// routes through localclient: it never reads files, redirects, or serves
// anything that is not an image, video, plain text or, from a board's folder, a download. A malformed path or a URL of an
// earlier connection generation answers 404.
type mediaHandler struct{ app *App }

var (
	profilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	numberPattern  = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	indexPattern   = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})$`)
	// scopePattern is a board's {scope}, escaped.
	scopePattern = regexp.MustCompile(`^([A-Za-z0-9_-]{1,128}|global%3A[a-z0-9][a-z0-9_-]{0,63})$`)
)

// forwardedHeaders are the response headers the page may see; Range requests
// need the last three.
var forwardedHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"}

func (h mediaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if client, scope, ok := h.boardRoute(r.URL.EscapedPath()); ok && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		boardMedia(w, r, client, scope)
		return
	}
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	open, ok := h.route(r.URL.EscapedPath())
	if !ok {
		http.NotFound(w, r)
		return
	}
	response, err := open(r.Context(), r.Header.Get("Range"))
	if err != nil {
		http.Error(w, "daemon unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	if response.StatusCode < 200 || response.StatusCode > 299 {
		// The page reads 410 (artifact evicted) from the status alone.
		w.WriteHeader(response.StatusCode)
		return
	}
	contentType, ok := playable(response.Header.Get("Content-Type"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, name := range forwardedHeaders {
		if value := response.Header.Get(name); value != "" {
			header.Set(name, value)
		}
	}
	header.Set("Content-Type", contentType)
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

// playable admits raster images, video and plain text (localapi.SafeMediaType
// of the daemon's type, case and parameters normalised); anything else (HTML,
// SVG in any spelling) could run in the page's origin.
func playable(contentType string) (string, bool) {
	safe, ok := localapi.SafeMediaType(contentType)
	if !ok || (strings.HasPrefix(safe, "text/") && input.CanonicalMIME(contentType) != "text/plain") {
		return "", false
	}
	return safe, true
}

// boardHeaders are the response headers of a board's media route.
var boardHeaders = []string{"Content-Type", "Content-Length", "Content-Disposition", "Content-Security-Policy", localapi.BoardMediaHeader}

// boardMedia passes a call of SteadBoard.files.readMedia (GET) or createPicture
// (POST) and the daemon's answer on as they are. The daemon sends files as
// downloads only and in small pieces. A piece goes to Wails in one write: Wails
// cannot fail a response that has begun, and WebKit copies all it has of a
// response with every write it gets.
func boardMedia(w http.ResponseWriter, r *http.Request, client *localclient.Client, scope string) {
	query := url.Values{}
	for _, name := range []string{"revision", "grant", "path", "offset", "version", "size"} {
		query.Set(name, r.URL.Query().Get(name))
	}
	response, err := client.BoardMedia(r.Context(), r.Method, scope, query, r.Body)
	var body []byte
	if err == nil {
		defer response.Body.Close()
		body, err = io.ReadAll(response.Body)
	}
	if err != nil {
		http.Error(w, "daemon unavailable", http.StatusBadGateway)
		return
	}
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	for _, name := range boardHeaders {
		if value := response.Header.Get(name); value != "" {
			header.Set(name, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(body)
}

// boardRoute parses /media/{generation}/{profile}/boards/{scope}/media.
func (h mediaHandler) boardRoute(path string) (*localclient.Client, string, bool) {
	client, rest, ok := h.profile(path)
	if !ok || len(rest) != 3 || rest[0] != "boards" || !scopePattern.MatchString(rest[1]) || rest[2] != "media" {
		return nil, "", false
	}
	scope, err := url.PathUnescape(rest[1])
	return client, scope, err == nil
}

type opener func(ctx context.Context, rng string) (*http.Response, error)

// profile parses the /media/{generation}/{profile} of an escaped path.
func (h mediaHandler) profile(path string) (client *localclient.Client, rest []string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) < 5 || parts[0] != "" || parts[1] != "media" || !profilePattern.MatchString(parts[3]) {
		return nil, nil, false
	}
	if !numberPattern.MatchString(parts[2]) {
		return nil, nil, false
	}
	generation, _ := strconv.ParseUint(parts[2], 10, 64)
	client, current, err := h.app.current()
	if err != nil || generation != current {
		return nil, nil, false
	}
	return client.Profile(parts[3]), parts[4:], true
}

// route parses an escaped path; any percent-escape fails the segment patterns,
// so an encoded dot or slash never reaches the daemon.
func (h mediaHandler) route(path string) (opener, bool) {
	client, rest, ok := h.profile(path)
	if !ok {
		return nil, false
	}
	switch {
	case len(rest) == 2 && rest[0] == "artifacts" && numberPattern.MatchString(rest[1]):
		aid, _ := strconv.ParseInt(rest[1], 10, 64)
		return func(ctx context.Context, rng string) (*http.Response, error) { return client.Artifact(ctx, aid, rng) }, true
	case len(rest) == 4 && rest[0] == "conversations" && idPattern.MatchString(rest[1]) && rest[2] == "attachments" && idPattern.MatchString(rest[3]):
		conv, id := rest[1], rest[3]
		return func(ctx context.Context, rng string) (*http.Response, error) {
			return client.StagedFile(ctx, conv, id, rng)
		}, true
	case len(rest) == 6 && rest[0] == "conversations" && idPattern.MatchString(rest[1]) && rest[2] == "messages" &&
		numberPattern.MatchString(rest[3]) && rest[4] == "attachments" && indexPattern.MatchString(rest[5]):
		conv := rest[1]
		mid, _ := strconv.ParseInt(rest[3], 10, 64)
		index, _ := strconv.Atoi(rest[5])
		return func(ctx context.Context, rng string) (*http.Response, error) {
			return client.Attachment(ctx, conv, mid, index, rng)
		}, true
	}
	return nil, false
}
