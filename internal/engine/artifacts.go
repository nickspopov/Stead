package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/store"
)

func init() {
	registerCapabilities(Capability{"artifacts.publish", "Publish a local image or MP4/WebM/QuickTime video (<=256MiB) for the owner to view in the desktop next to this cell. Playback only: never model input, not a message. Returns metadata. Oldest artifacts are evicted beyond 2GiB.", map[string]string{"path": "path of a regular file (relative paths resolve from the Python working directory; the file itself must not be a symlink)", "caption": "optional short caption, max 4096 bytes"}})
}

type artifactCellKey struct{}

// artifactCell links a publication to the Python cell (tool call) that made it.
type artifactCell struct {
	toolCallID string
	runID      string
}

const maxArtifactCaption = 4096

func (e *Engine) publishArtifact(ctx context.Context, conversation string, raw json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Path    string `json:"path"`
		Caption string `json:"caption"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	cell, ok := ctx.Value(artifactCellKey{}).(artifactCell)
	if !ok {
		return nil, errors.New("artifact publishing requires an active Python cell")
	}
	if !filepath.IsAbs(a.Path) {
		return nil, errors.New("artifact path must be absolute")
	}
	if len(a.Caption) > maxArtifactCaption {
		return nil, fmt.Errorf("caption exceeds %d bytes", maxArtifactCaption)
	}
	info, err := os.Lstat(a.Path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular file (symlink targets are not followed)", a.Path)
	}
	if info.Size() > store.MaxArtifactBytes {
		return nil, fmt.Errorf("%s: artifact exceeds %d MiB", a.Path, store.MaxArtifactBytes>>20)
	}
	file, err := os.Open(a.Path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s: file changed while opening", a.Path)
	}
	published, err := e.Store.PublishArtifact(ctx, store.Artifact{ConversationID: conversation, ToolCallID: cell.toolCallID, RunID: cell.runID, Name: filepath.Base(a.Path), Caption: a.Caption}, file)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"id": published.ID, "name": published.Name, "mime": published.MIME, "bytes": published.Bytes, "sha256": published.SHA256, "caption": published.Caption})
}
