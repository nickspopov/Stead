package main

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
)

// mediaHandler serves image attachments and artifacts to the page as
// /media/{generation}/{profile}/conversations/{conv}/messages/{mid}/attachments/{index}
// (sent images and files), staged composer files as
// /media/{generation}/{profile}/conversations/{conv}/attachments/{id}
// and /media/{generation}/{profile}/artifacts/{aid}. Wails hands it every
// request the embedded assets miss. It only forwards to the daemon's byte
// routes through localclient: it never reads files, redirects, or serves
// anything that is not an image, video or plain text. A malformed path or a URL of an
// earlier connection generation answers 404.
type mediaHandler struct{ app *App }

var (
	profilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	numberPattern  = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	indexPattern   = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})$`)
)

// forwardedHeaders are the response headers the page may see; Range requests
// need the last three.
var forwardedHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"}

func (h mediaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

type opener func(ctx context.Context, rng string) (*http.Response, error)

// route parses an escaped path; any percent-escape fails the segment patterns,
// so an encoded dot or slash never reaches the daemon.
func (h mediaHandler) route(path string) (opener, bool) {
	parts := strings.Split(path, "/")
	if len(parts) < 5 || parts[0] != "" || parts[1] != "media" || !profilePattern.MatchString(parts[3]) {
		return nil, false
	}
	if !numberPattern.MatchString(parts[2]) {
		return nil, false
	}
	generation, _ := strconv.ParseUint(parts[2], 10, 64)
	client, current, err := h.app.current()
	if err != nil || generation != current {
		return nil, false
	}
	client = client.Profile(parts[3])
	rest := parts[4:]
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
