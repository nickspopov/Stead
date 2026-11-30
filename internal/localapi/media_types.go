package localapi

import (
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/input"
)

// Attachment kinds: an inline image stored with the message, or a file the
// model received by path.
const (
	AttachmentImage = "image"
	AttachmentFile  = "file"
)

// CodeInvalidMedia answers 422 when stored media fails re-validation (size,
// pixel bound, format or encoding) and is not served.
const CodeInvalidMedia = "invalid_media"

// Attachment describes one image stored with a message (an owner input row or
// a tool result). Bytes is the decoded size from the stored base64 length.
// Fetch the bytes with GET /v1/profiles/{p}/conversations/{id}/messages/{mid}/attachments/{index},
// where mid is Row.ID for a user row and Step.ResultMessageID for a step.
// Images come first, then the files (Kind AttachmentFile) an owner row
// recorded, in input order, served by the same route; Name is the original
// file name. .../attachments/{index}/path answers the resolved AttachmentPath.
type Attachment struct {
	Index int    `json:"index"`
	Kind  string `json:"kind"`
	MIME  string `json:"mime"`
	Bytes int    `json:"bytes"`
	Name  string `json:"name,omitempty"`
}

// AttachmentPath is the resolved path of one attachment inside the artifact
// directory (symlinks resolved, a regular file), for Open and Reveal in Finder.
type AttachmentPath struct {
	Path string `json:"path"`
}

// CodeGone answers 410 for an artifact that was evicted by the retention cap
// or whose file is missing.
const CodeGone = "gone"

// Artifact is a file the agent published with artifacts.publish for owner
// playback only; it is never model input. Fetch the bytes (Range supported)
// with GET /v1/profiles/{p}/artifacts/{id}. Evicted artifacts answer 410.
type Artifact struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	MIME      string    `json:"mime"` // image/*, video/mp4, video/webm or video/quicktime
	Bytes     int64     `json:"bytes"`
	Caption   string    `json:"caption,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Evicted   bool      `json:"evicted,omitempty"`
}

// rasterTypes are the image types the page may load; anything else in image/
// (SVG above all) could be active content.
var rasterTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true, "image/avif": true}

// SafeMediaType is the Content-Type a page may load a file of type m as:
// raster images and video as they are, every text type (SVG and HTML
// included) as plain text; ok is false for anything else.
func SafeMediaType(m string) (string, bool) {
	m = input.CanonicalMIME(m)
	switch {
	case rasterTypes[m], strings.HasPrefix(m, "video/"):
		return m, true
	case strings.HasPrefix(m, "text/"), m == "application/json", m == "application/xml", m == "application/javascript", m == "image/svg+xml":
		return "text/plain; charset=utf-8", true
	}
	return "", false
}
