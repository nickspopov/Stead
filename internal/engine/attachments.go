package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

// MaxInputImages bounds the owner images of one input; maxCellImages bounds a Python cell.
// Slack accepts 10 files per message; local inputs stop at host.MaxInputAttachments.
const MaxInputImages = 10

func (e *Engine) RespondWithAttachments(ctx context.Context, id, text string, attachments []input.Attachment) (string, error) {
	return e.RespondInputWithAttachments(ctx, id, "", text, attachments)
}
func (e *Engine) RespondInputWithAttachments(ctx context.Context, id, inputKey, text string, attachments []input.Attachment) (string, error) {
	text, images, files, hostAt, err := prepareAttachments(text, attachments)
	if err != nil {
		return "", err
	}
	return e.respond(context.WithValue(ctx, hostTextKey{}, hostAt), id, text, images, files, inputKey)
}

// hostTextKey carries prepareAttachments' host-text offset to admission.
type hostTextKey struct{}

func (e *Engine) RespondSteered(ctx context.Context, id, inputKey, text string, attachments []input.Attachment, next func(context.Context, bool) ([]input.SteeringInput, error)) (string, error) {
	text, images, files, hostAt, err := prepareAttachments(text, attachments)
	if err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, hostTextKey{}, hostAt)
	var poll func(context.Context, string, bool) (bool, error)
	if next != nil {
		poll = func(ctx context.Context, run string, final bool) (bool, error) {
			inputs, err := next(ctx, final)
			if err != nil {
				return false, err
			}
			for _, steer := range inputs {
				text, images, files, hostAt, err := prepareAttachments(steer.Text, steer.Attachments)
				if err != nil {
					return false, err
				}
				source, sourceErr := e.inputSource(input.WithPeer(ctx, steer.Peer), steer.InputKey)
				if sourceErr != nil {
					return false, sourceErr
				}
				source.HostTextAt = hostAt
				appended, appendErr := e.Store.AppendRunMessage(ctx, run, steer.InputKey, store.Message{Role: "user", Text: text, Images: images, Files: files, Source: source})
				if appendErr != nil {
					return false, appendErr
				}
				if appended > 0 {
					e.observeMessages(id, run, []store.Message{{ID: appended, Role: "user"}})
				}
			}
			return len(inputs) > 0, nil
		}
	}
	return e.respondSteered(ctx, id, text, images, files, inputKey, poll)
}

// InputAttachmentsKey is the state key under which the host binds owner
// attachments ([]input.Attachment JSON) to host-owned work, by its dedup key,
// before the work is admitted.
func InputAttachmentsKey(conversation, dedupKey string) string {
	return "input-attachments/" + conversation + "/" + dedupKey
}

// inputAttachments adds the attachments bound to the work behind a "task:"
// input key to its text, images and files.
func (e *Engine) inputAttachments(ctx context.Context, conversation, inputKey, text string) (string, json.RawMessage, json.RawMessage, int, error) {
	if e.Tasks == nil || !strings.HasPrefix(inputKey, "task:") {
		return text, nil, nil, 0, nil
	}
	dedupKey, err := e.Tasks.InputDedupKey(ctx, inputKey)
	if err != nil || dedupKey == "" {
		return text, nil, nil, 0, err
	}
	raw, err := e.Store.GetState(ctx, InputAttachmentsKey(conversation, dedupKey))
	if err != nil || raw == nil {
		return text, nil, nil, 0, err
	}
	var attachments []input.Attachment
	if err = json.Unmarshal(raw, &attachments); err != nil {
		return text, nil, nil, 0, err
	}
	return prepareAttachments(text, attachments)
}

// prepareAttachments neutralises attachment lines already in text, appends one
// path line per attachment and returns the files in input order for the owner
// row, and where the appended lines begin (zero when none). Valid PNG, JPEG, GIF and WebP files up to 5 MiB each are also
// inline images, fitted to hostfiles.MaxImageSide and 10 MiB together; any other file, including a larger or undecodable
// image, reaches the model only by its path, whatever its size.
func prepareAttachments(text string, attachments []input.Attachment) (string, json.RawMessage, json.RawMessage, int, error) {
	var images []map[string]string
	var files []input.File
	imageBytes := 0
	text = input.Neutralize(text)
	hostAt := 0
	if len(attachments) > 0 {
		hostAt = len(text)
	}
	for _, a := range attachments {
		if a.Error != "" {
			text += "\nAttachment unavailable: " + input.Neutralize(a.Name) + ": " + a.Error
			continue
		}
		info, err := os.Stat(a.Path)
		if err != nil {
			return "", nil, nil, 0, err
		}
		file := input.File{Name: a.Name, MIME: input.CanonicalMIME(a.MIME), Bytes: info.Size(), Path: a.Path}
		if inlineImage(file.MIME) && info.Size() <= hostfiles.MaxImageBytes {
			data, err := readBounded(a.Path, hostfiles.MaxImageBytes)
			if err != nil {
				return "", nil, nil, 0, err
			}
			// An image that is too large or not decodable is still a file by its path.
			if fitted, mime, fitErr := hostfiles.FitImage(data, file.MIME); fitErr == nil {
				if len(images) >= MaxInputImages {
					return "", nil, nil, 0, fmt.Errorf("at most %d images may be attached per input", MaxInputImages)
				}
				imageBytes += len(fitted)
				if imageBytes > hostfiles.MaxImagesBytes {
					return "", nil, nil, 0, fmt.Errorf("input images exceed 10 MiB")
				}
				images = append(images, map[string]string{"mimeType": mime, "data": base64.StdEncoding.EncodeToString(fitted)})
				file.Inline = true
			}
		}
		text += "\n" + input.FileLine(file)
		files = append(files, file)
	}
	var encodedFiles, encodedImages json.RawMessage
	var err error
	if len(files) > 0 {
		if encodedFiles, err = json.Marshal(files); err != nil {
			return "", nil, nil, 0, err
		}
	}
	// Image bytes are captured before the corresponding user row is admitted.
	if len(images) > 0 {
		if encodedImages, err = json.Marshal(images); err != nil {
			return "", nil, nil, 0, err
		}
	}
	return text, encodedImages, encodedFiles, hostAt, nil
}

// inlineImage reports whether a MIME type is sent to the model as an image.
func inlineImage(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// readBounded reads at most max+1 bytes of path in one open.
func readBounded(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(max)+1))
}
