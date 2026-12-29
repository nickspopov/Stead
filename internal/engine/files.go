package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/kernel"
)

// LocalFile is the files.send receipt of a run that answers in the local chat.
// SendFile returns nil when it queued the file for Slack, else the local copy's
// Path, Bytes and SHA256.
type LocalFile struct {
	Route  string `json:"route"`
	Status string `json:"status"`
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Note   string `json:"note"`
}

const localFileNote = "Stored on this machine only; nothing was delivered and the desktop does not list it. Give this path in the local answer. For supported images and videos, use artifacts.publish on the original to preview in Desktop."

type cellImagesKey struct{}

const maxCellImages = 2

type cellImages struct {
	mu     sync.Mutex
	images []map[string]string
	bytes  int
	vision bool
	sealed bool
	// media allows video and audio; mediaBusy holds the cell's one media slot.
	media, mediaBusy bool
	audio            json.RawMessage
	note             any
	// recalled names the images that came from history.
	recalled []recalledImage
}

func (c *cellImages) snapshot() (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sealed = true
	if len(c.images) == 0 {
		return nil, nil
	}
	return json.Marshal(c.images)
}

func imageCapture(ctx context.Context) (*cellImages, error) {
	capture, ok := ctx.Value(cellImagesKey{}).(*cellImages)
	if !ok || capture == nil {
		return nil, errors.New("image attachment requires an active Python cell")
	}
	return capture, nil
}

// captureEncodedImages is shared by local-file and MCP result adapters. Validate
// the entire batch before admission; no failed batch leaves partial attachments.
func captureEncodedImages(ctx context.Context, images []map[string]string) error {
	capture, err := imageCapture(ctx)
	if err != nil {
		return err
	}
	if len(images) == 0 {
		return errors.New("at least one image is required")
	}
	if len(images) > maxCellImages {
		return errors.New("at most 2 images may be attached per Python cell")
	}
	total := 0
	validated := make([]map[string]string, 0, len(images))
	for _, item := range images {
		data := item["data"]
		if len(data) == 0 || len(data) > base64.StdEncoding.EncodedLen(hostfiles.MaxImageBytes) {
			return errors.New("image exceeds 5 MiB or is empty")
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(data)
		if err != nil || len(raw) == 0 || len(raw) > hostfiles.MaxImageBytes || base64.StdEncoding.EncodeToString(raw) != data {
			return errors.New("image data must be canonical base64 within the 5 MiB limit")
		}
		fitted, mime, err := hostfiles.FitImage(raw, item["mimeType"])
		if err != nil {
			return err
		}
		total += len(fitted)
		validated = append(validated, map[string]string{"mimeType": mime, "data": base64.StdEncoding.EncodeToString(fitted)})
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if capture.sealed {
		return errors.New("Python cell image capture is closed")
	}
	if capture.mediaBusy {
		return errors.New("images cannot be mixed with video or audio in one Python cell")
	}
	if !capture.vision {
		return errors.New("image attachment requires a selected model with image input in the model catalog")
	}
	if len(capture.images)+len(validated) > maxCellImages {
		return errors.New("at most 2 images may be attached per Python cell")
	}
	if capture.bytes+total > hostfiles.MaxImagesBytes {
		return errors.New("images exceed 10 MiB per-cell aggregate limit")
	}
	capture.images = append(capture.images, validated...)
	capture.bytes += total
	return nil
}

// fitHistoryImages fits the images of a history row to hostfiles.MaxImageSide
// when a request is built. Images are fitted on entry; this heals rows stored
// before that, which a provider may reject. An image that cannot be fitted
// without growing is left out and named in the text.
func fitHistoryImages(text string, raw json.RawMessage) (string, json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return text, raw, nil
	}
	var images []map[string]string
	if err := json.Unmarshal(raw, &images); err != nil {
		return "", nil, fmt.Errorf("history images: %w", err)
	}
	changed := false
	kept := images[:0:0]
	for _, item := range images {
		data, err := base64.StdEncoding.DecodeString(item["data"])
		if err == nil {
			fitted, mime, resized := hostfiles.HistoryImage(data, item["mimeType"])
			if !resized {
				kept = append(kept, item)
				continue
			}
			if fitted != nil {
				kept = append(kept, map[string]string{"mimeType": mime, "data": base64.StdEncoding.EncodeToString(fitted)})
				changed = true
				continue
			}
		}
		text += "\n[An image was left out: it could not be resized for the model.]"
		changed = true
	}
	if !changed {
		return text, raw, nil
	}
	if len(kept) == 0 {
		return text, nil, nil
	}
	encoded, err := json.Marshal(kept)
	return text, encoded, err
}

func (e *Engine) newCellImages(config Config) *cellImages {
	capture := &cellImages{media: config.Provider == mediaProvider && config.Model == mediaModel}
	for _, model := range e.Catalog() {
		if model.Provider == config.Provider && model.ID == config.Model {
			for _, input := range model.Input {
				if input == "image" {
					capture.vision = true
				}
			}
			break
		}
	}
	return capture
}

func (e *Engine) fileCapability(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Path       string   `json:"path"`
		Paths      []string `json:"paths"`
		Old        string   `json:"old_str"`
		New        string   `json:"new_str"`
		Content    string   `json:"content"`
		Query      string   `json:"query"`
		Overwrite  bool     `json:"overwrite"`
		Offset     int      `json:"offset"`
		Limit      int      `json:"limit"`
		Recursive  bool     `json:"recursive"`
		Regex      bool     `json:"regex"`
		IgnoreCase bool     `json:"ignore_case"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	var value any
	var err error
	switch method {
	case "files.edit", "files.read", "files.write", "files.list", "files.search":
		if !filepath.IsAbs(a.Path) {
			return nil, fmt.Errorf("%s path must be absolute", method)
		}
	}
	switch method {
	case "files.edit":
		value, err = hostfiles.Edit(a.Path, a.Old, a.New)
	case "files.read":
		page, readErr := hostfiles.Read(a.Path, hostfiles.ReadOptions{Offset: a.Offset, Limit: a.Limit})
		if readErr != nil {
			return nil, readErr
		}
		return fitReadPage(page)
	case "files.write":
		value, err = hostfiles.Write(a.Path, a.Content, a.Overwrite)
	case "files.list":
		value, err = hostfiles.List(a.Path, hostfiles.ListOptions{Offset: a.Offset, Limit: a.Limit, Recursive: a.Recursive})
	case "files.search":
		value, err = hostfiles.Search(a.Path, a.Query, hostfiles.SearchOptions{Offset: a.Offset, Limit: a.Limit, Recursive: a.Recursive, Regex: a.Regex, IgnoreCase: a.IgnoreCase})
	case "images.attach":
		if _, err := imageCapture(ctx); err != nil {
			return nil, err
		}
		if len(a.Paths) > maxCellImages {
			return nil, errors.New("at most 2 images may be attached per Python cell")
		}
		for _, p := range a.Paths {
			if !filepath.IsAbs(p) {
				return nil, errors.New("images.attach path must be absolute")
			}
		}
		images, loadErr := hostfiles.AttachImages(a.Paths...)
		if loadErr != nil {
			return nil, loadErr
		}
		var encoded []map[string]string
		var descriptions []map[string]any
		for _, image := range images {
			encoded = append(encoded, map[string]string{"mimeType": image.MIME, "data": base64.StdEncoding.EncodeToString(image.Data)})
			descriptions = append(descriptions, map[string]any{"path": image.Path, "mime_type": image.MIME, "width": image.Width, "height": image.Height})
		}
		response, marshalErr := json.Marshal(descriptions)
		if marshalErr != nil {
			return nil, marshalErr
		}
		if err := captureEncodedImages(ctx, encoded); err != nil {
			return nil, err
		}
		// Keep encoded bytes on the Go side. Only metadata crosses the kernel RPC.
		return response, nil
	default:
		return nil, errors.New("unknown file operation")
	}
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(encoded) > kernel.MaxHostBytes {
		return nil, fmt.Errorf("%s result exceeds %d-byte Python RPC limit; retry with a smaller limit and use next_offset pagination", method, kernel.MaxHostBytes)
	}
	return encoded, nil
}

// fitReadPage paginates the encoded RPC result, including JSON escapes and
// metadata. Never split a UTF-8 character or advance past an unread line.
func fitReadPage(page hostfiles.ReadResult) (json.RawMessage, error) {
	encoded, err := json.Marshal(page)
	if err != nil || len(encoded) <= kernel.MaxHostBytes {
		return encoded, err
	}
	lines := strings.SplitAfter(page.Content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	low, high := 0, len(lines)
	var best json.RawMessage
	for low < high {
		middle := (low + high + 1) / 2
		candidate := page
		candidate.Content = strings.Join(lines[:middle], "")
		candidate.NextOffset = page.Offset + middle
		candidate.Truncated = candidate.NextOffset < page.TotalLines
		data, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(data) <= kernel.MaxHostBytes {
			low, best = middle, data
		} else {
			high = middle - 1
		}
	}
	if low == 0 || len(best) == 0 {
		return nil, fmt.Errorf("line %d cannot fit the %d-byte encoded Python RPC limit; read it with Python directly or split the source into smaller lines", page.Offset+1, kernel.MaxHostBytes)
	}
	return best, nil
}
func init() {
	registerCapabilities(
		Capability{"files.edit", "Replace exactly one matching old string in a local UTF-8 file, preserving mode.", map[string]string{"path": "string required, absolute or relative to the Python working directory", "old_str": "string required exact unique match", "new_str": "string required"}},
		Capability{"files.read", "Read bounded UTF-8 file lines with explicit truncation.", map[string]string{"path": "string required, absolute or relative to the Python working directory", "offset": "line offset", "limit": "line count"}},
		Capability{"files.write", "Write new UTF-8 file; replacing requires overwrite=true.", map[string]string{"path": "string required, absolute or relative to the Python working directory", "content": "string", "overwrite": "bool"}},
		Capability{"files.list", "List local directory with bounded entries.", map[string]string{"path": "string required, absolute or relative to the Python working directory", "offset": "integer", "limit": "integer", "recursive": "bool"}},
		Capability{"files.search", "Search UTF-8 local files; skipped files and truncation are reported.", map[string]string{"path": "string required, absolute or relative to the Python working directory", "query": "string", "regex": "bool", "recursive": "bool", "ignore_case": "bool", "offset": "integer", "limit": "integer"}},
		Capability{"images.attach", "Attach local PNG/JPEG/GIF/WebP images for model vision, not base64 text.", map[string]string{"paths": "array of image path strings, absolute or relative to the Python working directory"}},
	)
}
