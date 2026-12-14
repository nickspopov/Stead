package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// WatchSpec describes one periodic observation. Notification options are exec-only.
type WatchSpec struct {
	Kind          string `json:"kind"`
	Target        string `json:"target"`
	NotifyInitial bool   `json:"notify_initial,omitempty"`
	NotifyEmpty   *bool  `json:"notify_empty,omitempty"`
}

type watchExecState struct {
	Stdout string `json:"stdout"`
}

const (
	maxWatchFileSize int64 = 16 << 20
	maxWatchHTTPSize int64 = 1 << 20
	// Bound the time an external observer can occupy a worker, including redirects.
	watchHTTPTimeout = 10 * time.Second
)

type watchFileState struct {
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type watchHTTPState struct {
	StatusCode int    `json:"status_code"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
}

func validateWatch(spec WatchSpec) error {
	if spec.Kind != "exec" && (spec.NotifyInitial || spec.NotifyEmpty != nil) {
		return errors.New("tasks: notification options require an exec watch")
	}
	switch spec.Kind {
	case "file", "exec":
		if !filepath.IsAbs(spec.Target) {
			return errors.New("tasks: watch target must be an absolute path")
		}
	case "http":
		target, err := url.Parse(spec.Target)
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil {
			return errors.New("tasks: HTTP watch target must be an http(s) URL with a host and no userinfo")
		}
	default:
		return errors.New("tasks: watch kind must be file, http or exec")
	}
	return nil
}

func observeWatch(ctx context.Context, spec WatchSpec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateWatch(spec); err != nil {
		return "", err
	}
	if spec.Kind == "exec" {
		return observeExecWatch(ctx, spec.Target)
	}
	if spec.Kind == "http" {
		return observeHTTPWatch(ctx, spec.Target)
	}
	return observeFileWatch(ctx, spec.Target)
}

func observeFileWatch(ctx context.Context, target string) (string, error) {
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return encodeWatchState(ctx, watchFileState{})
	}
	if err != nil {
		return "", fmt.Errorf("tasks: stat watch target: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("tasks: watch target must be a regular file (not a symlink)")
	}
	if info.Size() > maxWatchFileSize {
		return "", errors.New("tasks: watch file exceeds 16 MiB")
	}
	// Do not follow a replacement symlink or block on a replacement FIFO.
	file, err := os.OpenFile(target, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return encodeWatchState(ctx, watchFileState{})
	}
	if err != nil {
		return "", fmt.Errorf("tasks: open watch target: %w", err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return "", fmt.Errorf("tasks: stat open watch target: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("tasks: watch target must be a regular file")
	}
	if info.Size() > maxWatchFileSize {
		return "", errors.New("tasks: watch file exceeds 16 MiB")
	}
	digest, size, err := hashWatchBody(ctx, file, maxWatchFileSize)
	if err != nil {
		return "", err
	}
	return encodeWatchState(ctx, watchFileState{Exists: true, SHA256: digest, Size: size})
}

func observeHTTPWatch(ctx context.Context, target string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("tasks: create HTTP watch request: %w", err)
	}
	client := &http.Client{Timeout: watchHTTPTimeout}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("tasks: HTTP watch request: %w", err)
	}
	defer response.Body.Close()
	if response.ContentLength > maxWatchHTTPSize {
		return "", errors.New("tasks: HTTP watch body exceeds 1 MiB")
	}
	digest, size, err := hashWatchBody(ctx, response.Body, maxWatchHTTPSize)
	if err != nil {
		return "", err
	}
	return encodeWatchState(ctx, watchHTTPState{StatusCode: response.StatusCode, SHA256: digest, Size: size})
}

func hashWatchBody(ctx context.Context, body io.Reader, limit int64) (string, int64, error) {
	hash := sha256.New()
	reader := io.LimitReader(body, limit+1)
	buffer := make([]byte, 32<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, err := reader.Read(buffer)
		size += int64(n)
		if size > limit {
			return "", 0, fmt.Errorf("tasks: watch content exceeds %d bytes", limit)
		}
		_, _ = hash.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", 0, fmt.Errorf("tasks: read watch content: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func encodeWatchState(ctx context.Context, state any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(state)
	return string(encoded), err
}
