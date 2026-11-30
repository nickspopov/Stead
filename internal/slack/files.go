package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/input"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const maxFileBytes int64 = 32 * 1024 * 1024
const maxAttachments = 10

type Attachment = input.Attachment
type AttachmentHandler interface {
	RespondWithAttachments(context.Context, string, string, []Attachment) (string, error)
}

func trustedFileURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com") || strings.HasSuffix(host, ".slack-edge.com")
}
func (s *Service) attachments(ctx context.Context, refs []Attachment) []Attachment {
	out := make([]Attachment, 0, len(refs))
	for _, ref := range refs {
		a, err := s.download(ctx, ref)
		if err != nil {
			a = ref
			a.Error = safeFileError(err)
		}
		out = append(out, a)
	}
	return out
}
func safeFileError(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return "Slack file unavailable: " + ae.Code
	}
	return err.Error()
}
func (s *Service) download(ctx context.Context, a Attachment) (Attachment, error) {
	if a.ID == "" || strings.ContainsAny(a.ID, "/\\.\x00") {
		return a, errors.New("invalid file ID")
	}
	out, err := s.api(ctx, "files.info", s.cfg.BotToken, map[string]any{"file": a.ID})
	if err != nil {
		return a, err
	}
	var file struct {
		ID, Name string
		MIME     string `json:"mimetype"`
		Size     int64  `json:"size"`
		Private  string `json:"url_private_download"`
		Fallback string `json:"url_private"`
	}
	if err = json.Unmarshal(out["file"], &file); err != nil || file.ID != a.ID {
		return a, errors.New("file metadata mismatch")
	}
	if file.Size > maxFileBytes {
		return a, errors.New("file exceeds 32 MiB attachment limit")
	}
	raw := file.Private
	if raw == "" {
		raw = file.Fallback
	}
	if !trustedFileURL(raw) {
		return a, errors.New("file download URL outside Slack HTTPS allowlist")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return a, errors.New("invalid file URL")
	}
	allowAuth := strings.HasSuffix(req.URL.Hostname(), ".slack.com") || req.URL.Hostname() == "slack.com"
	if allowAuth {
		req.Header.Set("Authorization", "Bearer "+s.cfg.BotToken)
	}
	var res *http.Response
	for redirect := 0; redirect <= 4; redirect++ {
		res, err = s.client.Do(req)
		if err != nil {
			return a, errors.New("file download transport failed")
		}
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			location := res.Header.Get("Location")
			res.Body.Close()
			next, parseErr := req.URL.Parse(location)
			if parseErr != nil || !trustedFileURL(next.String()) {
				return a, errors.New("file redirect outside Slack HTTPS allowlist")
			}
			oldHost := req.URL.Hostname()
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, next.String(), nil)
			if err != nil {
				return a, errors.New("invalid file redirect")
			}
			allowAuth = allowAuth && next.Hostname() == oldHost
			if allowAuth {
				req.Header.Set("Authorization", "Bearer "+s.cfg.BotToken)
			}
			continue
		}
		break
	}
	if res == nil {
		return a, errors.New("file download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return a, errors.New("file download refused")
	}
	if res.ContentLength > maxFileBytes {
		return a, errors.New("file exceeds 32 MiB attachment limit")
	}
	if err = os.MkdirAll(s.cfg.ArtifactDir, 0700); err != nil {
		return a, errors.New("attachment directory unavailable")
	}
	name := filepath.Base(file.Name)
	if name == "." || name == "/" || name == "" {
		name = a.ID
	}
	// O_EXCL random local identity avoids overwriting earlier artifacts or following symlinks.
	path := filepath.Join(s.cfg.ArtifactDir, hostfiles.StagedName(newID(), name))
	dest, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return a, errors.New("attachment staging failed")
	}
	n, copyErr := io.Copy(dest, io.LimitReader(res.Body, maxFileBytes+1))
	closeErr := dest.Close()
	if copyErr != nil || closeErr != nil || n > maxFileBytes {
		os.Remove(path)
		return a, errors.New("attachment staging incomplete or too large")
	}
	// A peer's file opens only after the Gatekeeper prompt, as a browser download would.
	if err = hostfiles.Quarantine(path); err != nil {
		os.Remove(path)
		return a, errors.New("attachment quarantine failed")
	}
	a.Name = file.Name
	a.MIME = input.CanonicalMIME(file.MIME)
	a.Path = path
	a.Size = n
	return a, nil
}

// SendFile queues an artifact for one immutable route. A successful return means queued, not delivered.
func (s *Service) SendFile(ctx context.Context, routeID, path, title string) error {
	r, err := s.ledger.byID(ctx, routeID)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	file, err := s.openArtifact(abs)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	_, err = s.ledger.db.ExecContext(ctx, `INSERT INTO outbox(id,channel,thread,text,file_path) VALUES(?,?,?,?,?)`, newID(), r.Channel, r.Thread, title, abs)
	return err
}

// OpenRoot keeps resolution beneath the artifact root even if symlinks change concurrently.
func (s *Service) openArtifact(path string) (*os.File, error) {
	base, err := filepath.Abs(s.cfg.ArtifactDir)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("artifact path outside configured directory")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		file.Close()
		return nil, errors.New("artifact must be a regular file up to 32 MiB")
	}
	return file, nil
}
func (s *Service) upload(ctx context.Context, d delivery) (string, error) {
	file, err := s.openArtifact(d.FilePath)
	if err != nil {
		return "", &apiError{Code: "local_artifact_unavailable"}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return "", &apiError{Code: "local_artifact_read_failed"}
	}
	if int64(len(data)) > maxFileBytes {
		return "", &apiError{Code: "artifact_too_large"}
	}
	out, err := s.api(ctx, "files.getUploadURLExternal", s.cfg.BotToken, map[string]any{"filename": filepath.Base(d.FilePath), "length": len(data)})
	if err != nil {
		return "", err
	}
	var uploadURL, id string
	json.Unmarshal(out["upload_url"], &uploadURL)
	json.Unmarshal(out["file_id"], &id)
	if id == "" || !trustedFileURL(uploadURL) {
		return "", &apiError{Code: "invalid_upload_response", Unknown: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(data))
	if err != nil {
		return "", &apiError{Code: "invalid_upload_url"}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	// Upload URL is itself a bounded capability. Never attach the bot token.
	res, err := s.client.Do(req)
	if err != nil {
		return "", &apiError{Code: "upload_transport_failed", Unknown: true}
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	res.Body.Close()
	if res.StatusCode != 200 {
		return "", &apiError{Code: fmt.Sprintf("upload_http_%d", res.StatusCode), Unknown: true}
	}
	payload := map[string]any{"files": []map[string]string{{"id": id, "title": d.Text}}, "channel_id": d.Channel}
	if d.Thread != "" {
		payload["thread_ts"] = d.Thread
	}
	_, err = s.api(ctx, "files.completeUploadExternal", s.cfg.BotToken, payload)
	if err != nil {
		return "", err
	}
	return "file:" + id, nil
}

// SendConversationFile uses the immutable canonical route, never the current DM alias.
func (s *Service) SendConversationFile(ctx context.Context, conversationID, path, title string) error {
	var routeID string
	if err := s.ledger.db.QueryRowContext(ctx, `SELECT id FROM routes WHERE conversation=? AND reply_only=0 ORDER BY rowid LIMIT 1`, conversationID).Scan(&routeID); err != nil {
		return err
	}
	return s.SendFile(ctx, routeID, path, title)
}
