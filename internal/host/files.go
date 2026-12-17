package host

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/tasks"
)

// MaxArtifactBytes matches the Slack transport's artifact limit.
const MaxArtifactBytes int64 = 32 << 20

// maxArtifactsListed bounds LocalArtifacts to the newest entries.
const maxArtifactsListed = 200

// Artifact is a file a local conversation sent with files.send. The bytes are
// an immutable copy outside the model-writable staging directory.
type Artifact struct {
	Name      string    `json:"name"`
	Title     string    `json:"title,omitempty"`
	Path      string    `json:"path"`
	Bytes     int64     `json:"bytes"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

func (h *Host) artifactRoot(conversation string) string {
	return filepath.Join(h.Home, "local-artifacts", conversation)
}

// SendFile is engine.SendFile. Local roots, and runs of a Slack root that
// answer locally (owner input from a local client and work it started),
// register a copy of a staged file in the artifact list; other Slack root runs
// use the Slack transport; nothing local is ever handed to Slack.
func (h *Host) SendFile(ctx context.Context, conversation, path, title string) (*engine.LocalFile, error) {
	origin, err := h.Origin(ctx, conversation)
	if err != nil {
		return nil, err
	}
	if destination, ok := tasks.RunDestination(ctx, conversation); ok && destination == "" && origin == OriginSlack {
		origin = OriginLocal
	}
	switch origin {
	case OriginSlack:
		if h.SlackFile == nil {
			return nil, errors.New("file delivery unavailable: Slack transport disabled")
		}
		return nil, h.SlackFile(ctx, conversation, path, title)
	case OriginLocal:
		a, err := h.registerArtifact(conversation, path, title)
		if err != nil {
			return nil, err
		}
		return &engine.LocalFile{Path: a.Path, Bytes: a.Bytes, SHA256: a.SHA256}, nil
	default:
		return nil, errors.New("file delivery requires a root conversation")
	}
}

func (h *Host) registerArtifact(conversation, path, title string) (Artifact, error) {
	if h.ArtifactDir == "" {
		return Artifact{}, errors.New("artifact directory not configured")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Artifact{}, err
	}
	rel, err := filepath.Rel(h.ArtifactDir, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return Artifact{}, fmt.Errorf("artifact path outside configured directory %s", h.ArtifactDir)
	}
	// OpenRoot keeps resolution beneath the staging root even if symlinks change.
	root, err := os.OpenRoot(h.ArtifactDir)
	if err != nil {
		return Artifact{}, err
	}
	defer root.Close()
	source, err := root.Open(rel)
	if err != nil {
		return Artifact{}, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return Artifact{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxArtifactBytes {
		return Artifact{}, fmt.Errorf("artifact must be a regular file up to %d MiB", MaxArtifactBytes>>20)
	}
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	dir := h.artifactRoot(conversation)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return Artifact{}, err
	}
	now := time.Now().UTC()
	a := Artifact{Name: fmt.Sprintf("%d-%s", now.UnixNano(), filepath.Base(abs)), Title: title, CreatedAt: now}
	a.Path = filepath.Join(dir, a.Name)
	target, err := os.OpenFile(a.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Artifact{}, err
	}
	sum := sha256.New()
	a.Bytes, err = io.Copy(io.MultiWriter(target, sum), io.LimitReader(source, MaxArtifactBytes+1))
	if err == nil && a.Bytes > MaxArtifactBytes {
		err = errors.New("artifact grew beyond the size limit while copying")
	}
	if err == nil {
		err = target.Sync()
	}
	err = errors.Join(err, target.Close())
	if err != nil {
		os.Remove(a.Path)
		return Artifact{}, err
	}
	a.SHA256 = hex.EncodeToString(sum.Sum(nil))
	line, _ := json.Marshal(a)
	index, err := os.OpenFile(filepath.Join(dir, "index.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return Artifact{}, err
	}
	_, err = index.Write(append(line, '\n'))
	if err = errors.Join(err, index.Close()); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

// LocalArtifacts lists the newest registered artifacts of a conversation.
func (h *Host) LocalArtifacts(ctx context.Context, conversation string) ([]Artifact, error) {
	if _, err := h.Origin(ctx, conversation); err != nil {
		return nil, err
	}
	h.fileMu.Lock()
	defer h.fileMu.Unlock()
	file, err := os.Open(filepath.Join(h.artifactRoot(conversation), "index.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return []Artifact{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	out := []Artifact{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var a Artifact
		if err = json.Unmarshal(scanner.Bytes(), &a); err != nil {
			return nil, fmt.Errorf("artifact index: %w", err)
		}
		out = append(out, a)
		if len(out) > maxArtifactsListed {
			out = out[1:]
		}
	}
	return out, scanner.Err()
}
