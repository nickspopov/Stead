package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/kernel"
)

// Video and audio input exists only for this exact model.
const (
	mediaProvider  = "openai-codex"
	mediaModel     = "gpt-6.3-astra"
	maxVideoFrames = 10
	// maxMediaBytes bounds the decoded frames and audio of one tool row.
	maxMediaBytes = 5 << 20
)

var (
	sourceRefPattern = regexp.MustCompile(`^sediment://file_[A-Za-z0-9_-]+$`)
	cursorPattern    = regexp.MustCompile(`^[A-Za-z0-9._~:+/=-]{1,96}$`)
	mediaWordPattern = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

type videoViewer interface {
	VideoView(context.Context, json.RawMessage) (json.RawMessage, error)
}

type mediaAudio struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

func init() {
	registerCapabilities(
		Capability{"video.view", "Show the model one page of an owner-selected local MP4 (<=100MiB): up to 10 frames plus optional WAV audio after this cell; openai-codex/gpt-6.3-astra only. The first call uploads the file to OpenAI only with upload=true; reuse the returned source_ref (also after a failed view) for other windows and next_cursor pages. One video page or audio per cell, not mixed with images. Returns source_ref, metadata, timestamps and audio.", map[string]string{"path": "absolute MP4 path; requires upload=true; or source_ref", "upload": "bool, true consents to uploading path to OpenAI", "source_ref": "source_ref from an earlier video.view instead of path", "start": "optional inclusive start seconds, default 0", "end": "optional exclusive end seconds, default start+5, window <=30", "fps": "optional frames per second, default 1, <=10 frames per window", "resolution": "optional maximum short side in pixels, default 360", "audio": "optional bool, default true: include the window's audio", "cursor": "optional next_cursor from metadata of an earlier page; requires source_ref"}},
		Capability{"audio.attach", "Let the model hear one local WAV file (16-bit PCM, 1-2 channels, <=5MiB) after this cell; it is sent to OpenAI with the model request; openai-codex/gpt-6.3-astra only. One video page or audio per cell, not mixed with images. Returns format metadata.", map[string]string{"path": "absolute WAV path required"}},
	)
}

// reserveMedia claims the cell's single media slot before any file or network IO.
func (c *cellImages) reserveMedia() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.sealed:
		return errors.New("Python cell media capture is closed")
	case !c.media:
		return fmt.Errorf("video and audio input require the selected model %s/%s", mediaProvider, mediaModel)
	case c.mediaBusy:
		return errors.New("at most one video page or audio may be attached per Python cell")
	case len(c.images) > 0:
		return errors.New("video and audio cannot be mixed with images in one Python cell")
	}
	c.mediaBusy = true
	return nil
}

// failMedia frees the slot after a failed call; note, when set, keeps a
// reusable source_ref in the tool row even if Python discards the error.
func (c *cellImages) failMedia(note any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mediaBusy = false
	if note != nil && !c.sealed {
		c.note = note
	}
}

func (c *cellImages) commitMedia(ctx context.Context, images []map[string]string, audio json.RawMessage, note any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.sealed {
		return errors.New("Python cell media capture is closed")
	}
	c.images, c.audio, c.note = images, audio, note
	return nil
}

// taken returns the cell's audio and media note, or the origin of images
// recalled from history; call it after snapshot.
func (c *cellImages) taken() (json.RawMessage, any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.note == nil && len(c.recalled) > 0 {
		return c.audio, map[string]any{"kind": "recalled", "images": c.recalled}
	}
	return c.audio, c.note
}

func (e *Engine) mediaCapability(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	capture, err := imageCapture(ctx)
	if err != nil {
		return nil, err
	}
	type videoRequest struct {
		Path       string   `json:"path,omitempty"`
		SourceRef  string   `json:"source_ref,omitempty"`
		Start      *float64 `json:"start,omitempty"`
		End        *float64 `json:"end,omitempty"`
		FPS        *float64 `json:"fps,omitempty"`
		Resolution *int     `json:"resolution,omitempty"`
		Audio      *bool    `json:"audio,omitempty"`
		Cursor     string   `json:"cursor,omitempty"`
	}
	var video videoRequest
	var path string
	if method == "video.view" {
		var a struct {
			videoRequest
			Upload bool `json:"upload"`
		}
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, argumentError{err}
		}
		switch {
		case (a.Path == "") == (a.SourceRef == ""):
			return nil, errors.New("video.view requires exactly one of path or source_ref")
		case a.Path != "" && !a.Upload:
			return nil, errors.New("video.view uploads path to OpenAI only with upload=true; pass upload=True if the owner selected this video, or reuse a source_ref")
		case a.SourceRef != "" && a.Upload:
			return nil, errors.New("video.view: upload applies to path only; a source_ref is already uploaded")
		case a.SourceRef != "" && !sourceRefPattern.MatchString(a.SourceRef):
			return nil, errors.New("video.view: source_ref must be a sediment://file_… reference returned by video.view")
		case a.Cursor != "" && a.SourceRef == "":
			return nil, errors.New("video.view: cursor requires the source_ref of its first page")
		}
		video = a.videoRequest
	} else {
		var a struct {
			Path string `json:"path"`
		}
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, argumentError{err}
		}
		if !filepath.IsAbs(a.Path) {
			return nil, errors.New("audio.attach requires an absolute path")
		}
		path = a.Path
	}
	if run, reflector, err := e.reflectorRun(ctx, id); err != nil {
		return nil, err
	} else if reflector {
		return nil, fmt.Errorf("%s: unavailable to the reflector of run %s", method, run.ID)
	}
	if err := capture.reserveMedia(); err != nil {
		return nil, err
	}
	if method == "audio.attach" {
		result, err := attachAudio(ctx, capture, path)
		if err != nil {
			capture.failMedia(nil)
		}
		return result, err
	}
	viewer, ok := e.Provider.(videoViewer)
	if !ok {
		capture.failMedia(nil)
		return nil, errors.New("video.view: the provider bridge is not available")
	}
	request, err := json.Marshal(video)
	if err != nil {
		capture.failMedia(nil)
		return nil, err
	}
	response, err := viewer.VideoView(ctx, request)
	if err != nil {
		capture.failMedia(nil)
		return nil, fmt.Errorf("video.view: %w", err)
	}
	var out struct {
		SourceRef  string              `json:"source_ref"`
		Metadata   json.RawMessage     `json:"metadata"`
		Timestamps []float64           `json:"timestamps"`
		Images     []map[string]string `json:"images"`
		Audio      *mediaAudio         `json:"audio"`
		Error      string              `json:"error"`
	}
	if json.Unmarshal(response, &out) != nil || !sourceRefPattern.MatchString(out.SourceRef) {
		capture.failMedia(nil)
		return nil, errors.New("video.view: invalid provider bridge response; the video may have been uploaded")
	}
	failed := func(reason string) error {
		capture.failMedia(map[string]any{"kind": "video", "source_ref": out.SourceRef, "error": "this view failed; reuse source_ref"})
		return fmt.Errorf("video.view: the video is available as source_ref=%s, but this view failed: %s. Reuse that source_ref instead of path and upload; the host did not retry", out.SourceRef, reason)
	}
	if out.Error != "" {
		return nil, failed(clipText(out.Error, 512))
	}
	images, audio, err := validateVideoPage(out.Timestamps, out.Images, out.Audio)
	if err != nil {
		return nil, failed(err.Error())
	}
	if len(out.Metadata) == 0 || out.Metadata[0] != '{' {
		return nil, failed("invalid metadata")
	}
	result, err := json.Marshal(map[string]any{"source_ref": out.SourceRef, "metadata": out.Metadata, "timestamps": out.Timestamps, "frames": len(images), "audio": audio != nil})
	if err != nil || len(result) > kernel.MaxHostBytes {
		return nil, failed("metadata exceeds the Python RPC limit")
	}
	if err := capture.commitMedia(ctx, images, audio, videoNote(out.SourceRef, out.Timestamps, audio != nil, out.Metadata)); err != nil {
		return nil, failed(err.Error())
	}
	return result, nil
}

// validateVideoPage checks the frames and audio of one page and fits frames
// like any image; the result stays within maxMediaBytes decoded.
func validateVideoPage(timestamps []float64, frames []map[string]string, audio *mediaAudio) ([]map[string]string, json.RawMessage, error) {
	if len(frames) > maxVideoFrames || len(timestamps) != len(frames) || len(frames) == 0 && audio == nil {
		return nil, nil, fmt.Errorf("a page needs 1..%d frames with one timestamp each, or audio", maxVideoFrames)
	}
	total := 0
	images := make([]map[string]string, 0, len(frames))
	for i, frame := range frames {
		if timestamps[i] < 0 || math.IsInf(timestamps[i], 0) || math.IsNaN(timestamps[i]) {
			return nil, nil, errors.New("invalid frame timestamp")
		}
		raw, err := canonicalBase64(frame["data"])
		if err != nil {
			return nil, nil, fmt.Errorf("frame %d: %w", i+1, err)
		}
		fitted, mime, err := hostfiles.FitImage(raw, frame["mimeType"])
		if err != nil {
			return nil, nil, fmt.Errorf("frame %d: %w", i+1, err)
		}
		total += len(fitted)
		images = append(images, map[string]string{"mimeType": mime, "data": base64.StdEncoding.EncodeToString(fitted)})
	}
	var encoded json.RawMessage
	if audio != nil {
		if audio.MimeType != "audio/wav" {
			return nil, nil, errors.New("audio must be audio/wav")
		}
		raw, err := canonicalBase64(audio.Data)
		if err != nil {
			return nil, nil, fmt.Errorf("audio: %w", err)
		}
		if _, err := hostfiles.ParseWAV(raw); err != nil {
			return nil, nil, err
		}
		total += len(raw)
		if encoded, err = json.Marshal(audio); err != nil {
			return nil, nil, err
		}
	}
	if total > maxMediaBytes {
		return nil, nil, errors.New("frames and audio exceed 5 MiB")
	}
	if len(images) == 0 {
		images = nil
	}
	return images, encoded, nil
}

func canonicalBase64(data string) ([]byte, error) {
	if len(data) == 0 || len(data) > base64.StdEncoding.EncodedLen(maxMediaBytes) {
		return nil, errors.New("data is empty or exceeds 5 MiB")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != data {
		return nil, errors.New("data must be canonical base64")
	}
	return raw, nil
}

// videoNote is the part of a page the model keeps in the tool row whatever
// Python does with the result: only checked references, numbers and words.
func videoNote(sourceRef string, timestamps []float64, audio bool, metadata json.RawMessage) map[string]any {
	note := map[string]any{"kind": "video", "source_ref": sourceRef, "frame_timestamps": timestamps, "audio": audio}
	var m map[string]any
	_ = json.Unmarshal(metadata, &m)
	for key, value := range m {
		switch key {
		case "duration_seconds", "video_duration_seconds", "width", "height", "source_fps", "frame_count":
			if number, ok := value.(float64); ok {
				note[key] = number
			}
		case "has_audio":
			if flag, ok := value.(bool); ok {
				note[key] = flag
			}
		case "audio_status", "timestamp_basis":
			if word, ok := value.(string); ok && mediaWordPattern.MatchString(word) {
				note[key] = word
			}
		case "window_seconds":
			if pair, ok := value.([]any); ok && len(pair) == 2 {
				start, okStart := pair[0].(float64)
				end, okEnd := pair[1].(float64)
				if okStart && okEnd {
					note[key] = []float64{start, end}
				}
			}
		case "next_cursor":
			if cursor, ok := value.(string); ok {
				if cursorPattern.MatchString(cursor) {
					note[key] = cursor
				} else {
					note["next_cursor_in_python_result"] = true
				}
			}
		}
	}
	return note
}

func attachAudio(ctx context.Context, capture *cellImages, path string) (json.RawMessage, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("audio.attach requires a regular file; symlinks are not followed")
	}
	if info.Size() > maxMediaBytes {
		return nil, errors.New("audio.attach: the file exceeds 5 MiB")
	}
	data, err := readBounded(path, maxMediaBytes)
	if err != nil {
		return nil, err
	}
	if len(data) > maxMediaBytes {
		return nil, errors.New("audio.attach: the file exceeds 5 MiB")
	}
	format, err := hostfiles.ParseWAV(data)
	if err != nil {
		return nil, err
	}
	audio, err := json.Marshal(mediaAudio{MimeType: "audio/wav", Data: base64.StdEncoding.EncodeToString(data)})
	if err != nil {
		return nil, err
	}
	metadata := map[string]any{"kind": "audio", "mime_type": "audio/wav", "bytes": len(data), "channels": format.Channels, "sample_rate": format.SampleRate, "duration_seconds": format.Seconds}
	if err := capture.commitMedia(ctx, nil, audio, metadata); err != nil {
		return nil, err
	}
	return json.Marshal(metadata)
}

// projectMedia adapts a history row to a model without video and audio input:
// audio is left out and a video page keeps the frames an ordinary cell may
// attach, each omission named in the text.
func projectMedia(config Config, role, text string, images, audio json.RawMessage) (string, json.RawMessage, json.RawMessage, error) {
	if config.Provider == mediaProvider && config.Model == mediaModel {
		return text, images, audio, nil
	}
	if len(audio) > 0 {
		text += "\n[Audio was left out: the current model does not accept audio input.]"
	}
	if role != "tool" || len(images) == 0 {
		return text, images, nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(images, &items); err != nil {
		return "", nil, nil, fmt.Errorf("history images: %w", err)
	}
	if len(items) <= maxCellImages {
		return text, images, nil, nil
	}
	text += fmt.Sprintf("\n[Video frames %d-%d of %d were left out: the current model accepts at most %d images per tool result; frame_timestamps lists all frames in order.]", maxCellImages+1, len(items), len(items), maxCellImages)
	kept, err := json.Marshal(items[:maxCellImages])
	return text, kept, nil, err
}
