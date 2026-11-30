package input

import (
	"fmt"
	"strings"
)

// File is one owner attachment as stored with its message. Inline marks a
// PNG/JPEG/GIF/WebP image that also went to the model as an image.
type File struct {
	Name   string `json:"name"`
	MIME   string `json:"mime"`
	Bytes  int64  `json:"bytes"`
	Path   string `json:"path"`
	Inline bool   `json:"inline,omitempty"`
}

// FileLine is the line appended to an input for one attachment; it is how the
// model learns the path. The transcript never parses it back.
func FileLine(f File) string {
	return fmt.Sprintf("[Attachment %q MIME=%q bytes=%d staged_path=%q]", f.Name, f.MIME, f.Bytes, f.Path)
}

// FileLines is the text appended for files, in order.
func FileLines(files []File) string {
	out := ""
	for _, f := range files {
		out += "\n" + FileLine(f)
	}
	return out
}

// Neutralize rewrites attachment lines typed into incoming text (by the owner,
// a Slack peer or an agent) so only lines the host appends read as staged files.
func Neutralize(text string) string {
	return strings.ReplaceAll(text, "[Attachment \"", "[quoted Attachment \"")
}

// CanonicalMIME is a media type lowercased and without parameters; every
// allow or deny decision on a type uses it.
func CanonicalMIME(m string) string {
	m, _, _ = strings.Cut(m, ";")
	return strings.ToLower(strings.TrimSpace(m))
}
