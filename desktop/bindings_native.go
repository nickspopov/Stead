package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Native dialogs and the browser are variables so tests can replace them
// without a window.
var (
	confirmOpen = func(ctx context.Context, target string) (bool, error) {
		button, err := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
			Type:          runtime.QuestionDialog,
			Title:         "Open link in browser?",
			Message:       target,
			Buttons:       []string{"Open", "Cancel"},
			DefaultButton: "Cancel",
			CancelButton:  "Cancel",
		})
		return button == "Open", err
	}
	openBrowser = runtime.BrowserOpenURL
	chooseDir   = runtime.OpenDirectoryDialog
)

const maxBoardURLLength = 4096

func parseWebURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "only http and https links can be opened"})
	}
	return u, nil
}

func (a *App) openValidatedURL(target string, alwaysConfirm bool, host string) (bool, error) {
	if alwaysConfirm || !isLoopback(host) {
		ok, err := confirmOpen(a.ctx, target)
		if err != nil || !ok {
			return false, err
		}
	}
	openBrowser(a.ctx, target)
	return true, nil
}

// OpenURL opens an http or https link in the default browser. Any other scheme
// is refused. A link to a host other than this machine opens only after the
// owner confirms it in a native dialog, so the page cannot open one silently.
// It reports whether the link was opened.
func (a *App) OpenURL(raw string) (bool, error) {
	u, err := parseWebURL(raw)
	if err != nil {
		return false, err
	}
	return a.openValidatedURL(u.String(), false, u.Hostname())
}

// OpenBoardURL opens an http or https link activated inside an untrusted board.
// It rejects userinfo and oversized URLs and always asks the owner to confirm
// the destination in a native dialog, including for loopback hosts.
func (a *App) OpenBoardURL(raw string) (bool, error) {
	if len(raw) > maxBoardURLLength {
		return false, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "only http and https links can be opened"})
	}
	u, err := parseWebURL(raw)
	if err != nil {
		return false, err
	}
	if u.User != nil {
		return false, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "board links with userinfo cannot be opened"})
	}
	target := u.String()
	if len(target) > maxBoardURLLength {
		return false, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "only http and https links can be opened"})
	}
	return a.openValidatedURL(target, true, u.Hostname())
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ChooseDirectory asks the owner for the working directory of a new
// conversation. An empty result means cancelled.
func (a *App) ChooseDirectory() (string, error) {
	return chooseDir(a.ctx, runtime.OpenDialogOptions{Title: "Working directory for the new conversation", CanCreateDirectories: true})
}

// Owner attachments (spec §5 "Native, narrow"): the daemon copies a chosen or
// dropped file from its path, of any type and size; only pasted bytes cross
// the bridge. The page sees staged ids, metadata and the staged path.

var (
	chooseFiles     = runtime.OpenMultipleFilesDialog
	revealPath      = func(path string) error { return exec.Command("open", "-R", path).Run() }
	openPath        = func(path string) error { return exec.Command("open", path).Run() }
	confirmOpenFile = func(ctx context.Context, path string) (bool, error) {
		button, err := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
			Type:          runtime.QuestionDialog,
			Title:         "Open this file with its default app?",
			Message:       path,
			Buttons:       []string{"Open", "Cancel"},
			DefaultButton: "Cancel",
			CancelButton:  "Cancel",
		})
		return button == "Open", err
	}
	emitDrop = func(ctx context.Context, paths []string) { runtime.EventsEmit(ctx, dropEvent, paths) }
)

// dropEvent tells the page which paths were dropped on the window, after Go
// recorded them, so StageDropped never races the recording.
const dropEvent = "stead:drop"

// dropped holds the paths runtime.OnFileDrop or ChooseFiles delivered and StageDropped has
// not consumed yet, and how often: two drafts can hold the same file.
// StageDropped accepts no other path.
var dropped = struct {
	sync.Mutex
	paths map[string]int
}{paths: map[string]int{}}

// watchDrops records native file drops; main.go calls it at startup.
func watchDrops(ctx context.Context) {
	runtime.OnFileDrop(ctx, func(_, _ int, paths []string) {
		dropped.Lock()
		for _, p := range paths {
			dropped.paths[p]++
		}
		dropped.Unlock()
		emitDrop(ctx, paths)
	})
}

// ChooseAttachments opens the native file dialog and stages the chosen files
// for conversationID. An empty list means cancelled.
func (a *App) ChooseAttachments(profile, conversationID string) (Reply[[]localapi.StagedAttachment], error) {
	paths, err := chooseFiles(a.ctx, runtime.OpenDialogOptions{Title: "Attach files"})
	if err != nil {
		return Reply[[]localapi.StagedAttachment]{}, pageError(err)
	}
	return a.stageFiles(profile, conversationID, paths)
}

// ChooseFiles opens the native file dialog before there is a conversation to
// stage in; StageDropped accepts the chosen paths. An empty list means cancelled.
func (a *App) ChooseFiles() ([]string, error) {
	paths, err := chooseFiles(a.ctx, runtime.OpenDialogOptions{Title: "Attach files"})
	if err != nil {
		return nil, pageError(err)
	}
	dropped.Lock()
	defer dropped.Unlock()
	for _, p := range paths {
		dropped.paths[p]++
	}
	return paths, nil
}

// StageDropped stages files that were dropped on the window or chosen with
// ChooseFiles. Any other path is refused, and each choice can be staged once.
func (a *App) StageDropped(profile, conversationID string, paths []string) (Reply[[]localapi.StagedAttachment], error) {
	dropped.Lock()
	for _, p := range paths {
		if dropped.paths[p] == 0 {
			dropped.Unlock()
			return Reply[[]localapi.StagedAttachment]{}, invalidRequest("only files that you dropped or chose can be attached")
		}
	}
	for _, p := range paths {
		if dropped.paths[p]--; dropped.paths[p] <= 0 {
			delete(dropped.paths, p)
		}
	}
	dropped.Unlock()
	reply, err := a.stageFiles(profile, conversationID, paths)
	if err != nil { // it can be tried again
		dropped.Lock()
		defer dropped.Unlock()
		for _, p := range paths {
			dropped.paths[p]++
		}
	}
	return reply, err
}

// StageClipboardFile stages one pasted file given as base64; pasted bytes
// keep the upload route's 5 MiB limit.
func (a *App) StageClipboardFile(profile, conversationID, name, mime, data string) (Reply[localapi.StagedAttachment], error) {
	if base64.StdEncoding.DecodedLen(len(data)) > localapi.MaxAttachmentBytes+2 {
		return Reply[localapi.StagedAttachment]{}, invalidRequest("pasted file exceeds the 5 MiB limit")
	}
	file, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return Reply[localapi.StagedAttachment]{}, invalidRequest("pasted file is not valid base64")
	}
	if len(file) > localapi.MaxAttachmentBytes {
		return Reply[localapi.StagedAttachment]{}, invalidRequest("pasted file exceeds the 5 MiB limit")
	}
	if name == "" {
		name = "Pasted file"
	}
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.StagedAttachment, error) {
		return c.StageAttachment(ctx, conversationID, name, mime, file)
	})
}

func (a *App) stageFiles(profile, conversationID string, paths []string) (Reply[[]localapi.StagedAttachment], error) {
	if len(paths) > localapi.MaxInputAttachments {
		return Reply[[]localapi.StagedAttachment]{}, invalidRequest(fmt.Sprintf("at most %d files per message", localapi.MaxInputAttachments))
	}
	return call(a, profile, func(ctx context.Context, c *localclient.Client) ([]localapi.StagedAttachment, error) {
		staged := []localapi.StagedAttachment{}
		for _, path := range paths {
			s, err := c.StageAttachmentPath(ctx, conversationID, path)
			if err != nil {
				return nil, err
			}
			staged = append(staged, s)
		}
		return staged, nil
	})
}

// RemoveAttachment deletes the staged copy of a chip the owner removed.
func (a *App) RemoveAttachment(profile, conversationID, stagedID string) error {
	_, err := call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.DeleteStaged(ctx, conversationID, stagedID)
	})
	return err
}

// OpenFile opens a staged (stagedID) or sent (messageID, index) attachment of
// conversationID in its default app; RevealFile shows it in Finder. The daemon
// resolves the attachment to a regular file beneath its artifact directory and
// exactly that path reaches macOS. A file whose type could run code opens
// only after the owner confirms the path in a native dialog.
func (a *App) OpenFile(profile, conversationID, stagedID string, messageID int64, index int) error {
	path, err := a.attachmentPath(profile, conversationID, stagedID, messageID, index)
	if err != nil {
		return err
	}
	if !openableExtensions[strings.ToLower(filepath.Ext(path))] {
		ok, err := confirmOpenFile(a.ctx, path)
		if err != nil || !ok {
			return err
		}
	}
	if err := openPath(path); err != nil {
		return pageError(err)
	}
	return nil
}

func (a *App) RevealFile(profile, conversationID, stagedID string, messageID int64, index int) error {
	path, err := a.attachmentPath(profile, conversationID, stagedID, messageID, index)
	if err != nil {
		return err
	}
	if err := revealPath(path); err != nil {
		return pageError(err)
	}
	return nil
}

func (a *App) attachmentPath(profile, conversationID, stagedID string, messageID int64, index int) (string, error) {
	reply, err := call(a, profile, func(ctx context.Context, c *localclient.Client) (string, error) {
		if stagedID != "" {
			return c.StagedPath(ctx, conversationID, stagedID)
		}
		return c.AttachmentPath(ctx, conversationID, messageID, index)
	})
	return reply.Data, err
}

// openableExtensions open without a question: documents, media and plain
// text, whose default apps do not run them.
var openableExtensions = map[string]bool{
	".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".heic": true, ".tiff": true,
	".mp4": true, ".mov": true, ".m4v": true, ".webm": true, ".mp3": true, ".m4a": true, ".wav": true,
	".txt": true, ".md": true, ".csv": true, ".tsv": true, ".log": true, ".json": true, ".yaml": true, ".yml": true,
	".docx": true, ".xlsx": true, ".pptx": true, ".pages": true, ".numbers": true, ".key": true, ".zip": true,
}

// artifactExtensions name the copy RevealArtifact makes, so Finder and the
// player apps recognise it.
var artifactExtensions = map[string]string{
	"video/mp4": ".mp4", "video/webm": ".webm", "video/quicktime": ".mov",
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
}

// RevealArtifact copies one artifact out of the daemon into a private temp
// directory and shows the copy in Finder, for a video the page cannot play.
func (a *App) RevealArtifact(profile string, artifactID int64) error {
	reply, err := call(a, profile, func(ctx context.Context, c *localclient.Client) (string, error) {
		response, err := c.Artifact(ctx, artifactID, "")
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusGone {
			return "", &localclient.Error{Status: response.StatusCode, Code: localapi.CodeGone, Message: "artifact unavailable"}
		}
		if response.StatusCode != http.StatusOK {
			return "", &localclient.Error{Status: response.StatusCode, Code: localapi.CodeNotFound, Message: "artifact not found"}
		}
		// A fresh O_EXCL file per export: a pre-existing path or symlink cannot redirect the write.
		f, err := os.CreateTemp("", fmt.Sprintf("Stead-%s-artifact-%d-*%s", profile, artifactID, artifactExtensions[response.Header.Get("Content-Type")]))
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(f, response.Body); err != nil {
			f.Close()
			return "", err
		}
		return f.Name(), f.Close()
	})
	if err != nil {
		return err
	}
	if err := revealPath(reply.Data); err != nil {
		return pageError(err)
	}
	return nil
}

func invalidRequest(message string) error {
	return pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: message})
}
