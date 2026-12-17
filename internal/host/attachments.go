package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/input"
)

const (
	// attachmentProfile is the one profile this daemon serves.
	attachmentProfile = "default"
	// The image byte limits match engine prepareAttachments; the count stays within engine.MaxInputImages.
	MaxInputAttachments = 8
	attachmentTTL       = 24 * time.Hour
	maxAttachmentName   = 255
)

// StagedAttachment is an owner file waiting to be referenced by one input; Path
// is its copy in the artifact directory. RequestID is set once an input.submit
// consumed it.
type StagedAttachment struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Name           string `json:"name"`
	MIME           string `json:"mime"`
	Bytes          int    `json:"bytes"`
	Path           string `json:"path"`
	// Inline is set when the copy is a decodable PNG/JPEG/GIF/WebP of at most
	// 5 MiB, the images the engine sends inline and the tray shows as images.
	Inline    bool      `json:"inline,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	RequestID string    `json:"request_id,omitempty"`
}

func (h *Host) attachmentDir() string {
	return filepath.Join(h.Home, "attachments", attachmentProfile)
}

// StageAttachment stores pasted bytes of any type for a root (see stage).
func (h *Host) StageAttachment(ctx context.Context, conversation, name, mime string, data []byte) (StagedAttachment, error) {
	return h.stage(ctx, conversation, name, mime, bytes.NewReader(data))
}

// StageFile copies the regular file at path for a root (see stage); a
// file that is not an inline image has no size limit.
func (h *Host) StageFile(ctx context.Context, conversation, path string) (StagedAttachment, error) {
	// Stat before open: opening a FIFO or device would block or read forever.
	info, err := os.Stat(path)
	if err != nil {
		return StagedAttachment{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if !info.Mode().IsRegular() {
		return StagedAttachment{}, fmt.Errorf("%w: %s is not a regular file", ErrInvalid, filepath.Base(path))
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return StagedAttachment{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil || !info.Mode().IsRegular() {
		return StagedAttachment{}, fmt.Errorf("%w: %s is not a regular file", ErrInvalid, filepath.Base(path))
	}
	return h.stage(ctx, conversation, filepath.Base(path), "", f)
}

// stage copies one owner file of any type and size to <artifact dir>/<id>-<name>
// (hostfiles.StagedName), as Slack stages files, quarantined like a download,
// and records it under <home>/attachments/<profile>/<id>.json. The engine
// decides which images go inline. Unsent staged files older than 24 hours are
// deleted. Cancelling ctx stops the copy.
func (h *Host) stage(ctx context.Context, conversation, name, mime string, r io.Reader) (StagedAttachment, error) {
	if _, err := h.requireRoot(ctx, conversation); err != nil {
		return StagedAttachment{}, err
	}
	if h.ArtifactDir == "" {
		return StagedAttachment{}, errors.New("artifact directory not configured")
	}
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || len(name) > maxAttachmentName {
		name = ""
	}
	buffered := bufio.NewReaderSize(r, 512)
	head, _ := buffered.Peek(512)
	mime = DetectMIME(name, head, mime)
	staged := StagedAttachment{ID: newID(), ConversationID: conversation, Name: name, MIME: mime, CreatedAt: time.Now().UTC()}
	file := name
	if file == "" {
		file = "attachment"
	}
	if err := os.MkdirAll(h.ArtifactDir, 0o700); err != nil {
		return StagedAttachment{}, err
	}
	staged.Path = filepath.Join(h.ArtifactDir, hostfiles.StagedName(staged.ID, file))
	n, err := copyNew(staged.Path, contextReader{ctx, buffered})
	if err != nil {
		return StagedAttachment{}, err
	}
	if err = hostfiles.Quarantine(staged.Path); err != nil {
		_ = os.Remove(staged.Path)
		return StagedAttachment{}, err
	}
	staged.Inline = inlineImage(mime) && n <= hostfiles.MaxImageBytes && decodable(staged.Path, mime)
	staged.Bytes = int(n)
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	dir := h.attachmentDir()
	if err = os.MkdirAll(dir, 0o700); err != nil {
		_ = os.Remove(staged.Path)
		return StagedAttachment{}, err
	}
	h.sweepAttachments(dir)
	if err = h.writeStaged(staged); err != nil {
		_ = os.Remove(staged.Path)
		return StagedAttachment{}, err
	}
	return staged, nil
}

// contextReader stops a long copy once its request is cancelled.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func copyNew(path string, r io.Reader) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return n, err
}

// DetectMIME prefers a specific claimed type, then the sniffed content, then
// the extension. Sniffed text stays text/plain: the system table maps .ts to
// video/mp2t.
func DetectMIME(name string, head []byte, claimed string) string {
	claimed = input.CanonicalMIME(claimed)
	if claimed != "" && claimed != "application/octet-stream" {
		return claimed
	}
	sniffed := input.CanonicalMIME(http.DetectContentType(head))
	if sniffed != "application/octet-stream" {
		return sniffed
	}
	if byExt := input.CanonicalMIME(mime.TypeByExtension(filepath.Ext(name))); byExt != "" {
		return byExt
	}
	return sniffed
}

// decodable reads at most 5 MiB of path and validates it as an image of mime.
func decodable(path, mime string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, hostfiles.MaxImageBytes+1))
	if err != nil {
		return false
	}
	_, err = hostfiles.ValidateImage(data, mime)
	return err == nil
}

// removeCopy unlinks a staged copy as the directory entry it was created as:
// a link that replaced it is removed itself, never its target.
func (h *Host) removeCopy(path string) error {
	if h.ArtifactDir == "" || filepath.Dir(path) != filepath.Clean(h.ArtifactDir) {
		return nil
	}
	root, err := os.OpenRoot(h.ArtifactDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.Remove(filepath.Base(path)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func inlineImage(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// sweepAttachments deletes records older than 24 hours, and the copy of an
// expired record that was never sent; a sent copy stays in the artifact
// directory, where the transcript still finds it.
func (h *Host) sweepAttachments(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) <= attachmentTTL {
			continue
		}
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok {
			if a, err := h.readStaged(id); err == nil && a.RequestID == "" {
				_ = h.removeCopy(a.Path)
			}
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func (h *Host) writeStaged(a StagedAttachment) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(h.attachmentDir(), a.ID+".json"), data, 0o600)
}

func validAttachmentID(id string) bool {
	return validRequestID(id) && !strings.ContainsAny(id, ".:")
}

func (h *Host) readStaged(id string) (StagedAttachment, error) {
	var a StagedAttachment
	if !validAttachmentID(id) {
		return a, fmt.Errorf("%w: attachment %q", ErrInvalid, id)
	}
	data, err := os.ReadFile(filepath.Join(h.attachmentDir(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return a, fmt.Errorf("%w: attachment %s is not staged (expired or unknown)", ErrInvalid, id)
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(data, &a)
}

// OpenStaged opens one file staged for a root, also after it was sent
// and until its record expires, so the composer can show it.
func (h *Host) OpenStaged(ctx context.Context, conversation, id string) (StagedAttachment, *os.File, error) {
	if _, err := h.requireRoot(ctx, conversation); err != nil {
		return StagedAttachment{}, nil, err
	}
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	notFound := fmt.Errorf("%w: attachment %s is not staged in this conversation (expired or unknown)", ErrNotFound, id)
	a, err := h.readStaged(id)
	if errors.Is(err, ErrInvalid) || (err == nil && a.ConversationID != conversation) {
		return StagedAttachment{}, nil, notFound
	}
	if err != nil {
		return StagedAttachment{}, nil, err
	}
	f, err := h.OpenArtifactFile(a.Path)
	if errors.Is(err, ErrNotFound) {
		return StagedAttachment{}, nil, notFound
	}
	return a, f, err
}

// ResolveArtifact resolves symlinks in path and returns it when it names a
// regular file beneath the artifact directory, where staged and sent
// attachments are kept. Callers act on the returned path only.
func (h *Host) ResolveArtifact(path string) (string, error) {
	notFound := fmt.Errorf("%w: file %s is not in the artifact directory", ErrNotFound, filepath.Base(path))
	if h.ArtifactDir == "" || !filepath.IsAbs(path) {
		return "", notFound
	}
	root, err := filepath.EvalSymlinks(h.ArtifactDir)
	if err != nil {
		return "", notFound
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", notFound
	}
	if rel, err := filepath.Rel(root, resolved); err != nil || !filepath.IsLocal(rel) {
		return "", notFound
	}
	if info, err := os.Lstat(resolved); err != nil || !info.Mode().IsRegular() {
		return "", notFound
	}
	return resolved, nil
}

// OpenArtifactFile opens a regular file beneath the artifact directory; the
// open stays beneath the root even if a link changes after ResolveArtifact.
func (h *Host) OpenArtifactFile(path string) (*os.File, error) {
	resolved, err := h.ResolveArtifact(path)
	if err != nil {
		return nil, err
	}
	rootDir, err := filepath.EvalSymlinks(h.ArtifactDir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(rootDir, resolved)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(path))
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(path))
	}
	return f, nil
}

// DeleteStaged removes an unsent staged file and its record, for a chip the
// owner removed from the tray. A sent one stays: its message refers to it.
func (h *Host) DeleteStaged(ctx context.Context, conversation, id string) error {
	if _, err := h.requireRoot(ctx, conversation); err != nil {
		return err
	}
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	a, err := h.readStaged(id)
	if errors.Is(err, ErrInvalid) || (err == nil && a.ConversationID != conversation) {
		return fmt.Errorf("%w: attachment %s is not staged in this conversation", ErrNotFound, id)
	}
	if err != nil {
		return err
	}
	if a.RequestID != "" {
		return fmt.Errorf("%w: attachment %s was already sent", ErrInvalid, id)
	}
	if err = h.removeCopy(a.Path); err != nil {
		return err
	}
	return os.Remove(filepath.Join(h.attachmentDir(), id+".json"))
}

// StagedPath is the resolved artifact path of one file staged for conversation.
func (h *Host) StagedPath(ctx context.Context, conversation, id string) (string, error) {
	a, f, err := h.OpenStaged(ctx, conversation, id)
	if err != nil {
		return "", err
	}
	f.Close()
	return h.ResolveArtifact(a.Path)
}

// bindAttachments consumes staged attachments for one input request and binds
// them to its work by dedup key before admission, so the engine finds them
// when the input row is written. A retry of the same request reuses the same
// staged ids; an id consumed by another request is rejected.
func (h *Host) bindAttachments(ctx context.Context, conversation, requestID string, ids []string) error {
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	attachments := make([]input.Attachment, 0, len(ids))
	staged := make([]StagedAttachment, 0, len(ids))
	total := 0
	for _, id := range ids {
		a, err := h.readStaged(id)
		if err != nil {
			return err
		}
		if a.ConversationID != conversation {
			return fmt.Errorf("%w: attachment %s belongs to another conversation", ErrInvalid, id)
		}
		if a.RequestID != "" && a.RequestID != requestID {
			return fmt.Errorf("%w: attachment %s was already sent", ErrInvalid, id)
		}
		if a.Inline {
			total += a.Bytes
		}
		if total > hostfiles.MaxImagesBytes {
			return fmt.Errorf("%w: input images exceed 10 MiB", ErrInvalid)
		}
		staged = append(staged, a)
		attachments = append(attachments, input.Attachment{ID: a.ID, Name: a.Name, MIME: a.MIME, Path: a.Path, Size: int64(a.Bytes)})
	}
	raw, err := json.Marshal(attachments)
	if err != nil {
		return err
	}
	if err = h.Store.PutState(ctx, engine.InputAttachmentsKey(conversation, inputKey(requestID)), raw); err != nil {
		return err
	}
	for _, a := range staged {
		a.RequestID = requestID
		if err = h.writeStaged(a); err != nil {
			return err
		}
	}
	return nil
}
