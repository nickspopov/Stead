package context

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/store"
)

const (
	// maxFoldImages is the provider bridge's image limit for one user row,
	// the row a summary call carries its images on.
	maxFoldImages = 10
	// maxFoldEncodedBytes bounds the base64 of a summary call's images, so a
	// fold prompt still fits the bridge's 16 MiB request frame.
	maxFoldEncodedBytes = 12 << 20
)

// foldMedia is one image or audio of a fold's transcript; audio has no data
// and is never attached.
type foldMedia struct {
	row      int
	id       int64
	n, of    int
	mime     string
	data     string
	decoded  int
	seconds  int
	attached bool
}

// foldImages selects the images of messages that a summary call carries as
// native images, and writes the legend that maps each of them, and each image
// and audio it does not carry, to its source message. Messages are walked
// newest first and a message's images in order; an image is attached when it
// fits what is left of the count, of maxBytes and MaxImageBytes decoded, of
// maxFoldEncodedBytes encoded and of maxTokens, where each image costs
// imageTokens and the legend its text. images holds the attached images in
// transcript order; cost is what images and legend take of maxTokens.
func foldImages(messages []store.Message, maxBytes, maxTokens, imageTokens int) (images json.RawMessage, legend string, cost int, err error) {
	var media []foldMedia
	for row, m := range messages {
		if len(m.Audio) > 0 {
			data, seconds, err := historyAudio(m.Audio)
			if err != nil {
				return nil, "", 0, err
			}
			media = append(media, foldMedia{row: row, id: m.ID, mime: "audio/wav", decoded: len(data), seconds: seconds})
		}
		if len(m.Images) == 0 {
			continue
		}
		var stored []struct {
			MIME string `json:"mimeType"`
			Data string `json:"data"`
		}
		if err := json.Unmarshal(m.Images, &stored); err != nil {
			return nil, "", 0, fmt.Errorf("invalid history image metadata: %w", err)
		}
		for i, image := range stored {
			switch image.MIME {
			case "image/png", "image/jpeg", "image/gif", "image/webp":
			default:
				return nil, "", 0, errors.New("invalid history image MIME")
			}
			data, err := base64.StdEncoding.Strict().DecodeString(image.Data)
			if err != nil || len(data) == 0 || base64.StdEncoding.EncodeToString(data) != image.Data {
				return nil, "", 0, errors.New("invalid history image base64")
			}
			media = append(media, foldMedia{row: row, id: m.ID, n: i + 1, of: len(stored), mime: image.MIME, data: image.Data, decoded: len(data)})
		}
	}
	if len(media) == 0 {
		return nil, "", 0, nil
	}
	maxBytes = min(maxBytes, MaxImageBytes)
	count, decoded, encoded := 0, 0, 0
	for end := len(media); end > 0; {
		start := end - 1
		for start > 0 && media[start-1].row == media[end-1].row {
			start--
		}
		for i := start; i < end; i++ {
			m := &media[i]
			if m.data != "" && count < maxFoldImages && decoded+m.decoded <= maxBytes && encoded+len(m.data) <= maxFoldEncodedBytes && (count+1)*imageTokens <= maxTokens {
				m.attached = true
				count, decoded, encoded = count+1, decoded+m.decoded, encoded+len(m.data)
			}
		}
		end = start
	}
	for {
		legend = foldLegend(media, count)
		cost = textTokens(len(legend)) + count*imageTokens
		if cost <= maxTokens {
			break
		}
		if count == 0 {
			return nil, "", 0, fmt.Errorf("the media legend of [m%d] to [m%d] takes %d tokens, over %d: %w", messages[0].ID, messages[len(messages)-1].ID, cost, maxTokens, ErrBudget)
		}
		// The legend does not fit beside the images: give up the oldest attached one.
		i := 0
		for !media[i].attached {
			i++
		}
		media[i].attached = false
		count--
	}
	if count == 0 {
		return nil, legend, cost, nil
	}
	attached := make([]map[string]string, 0, count)
	for _, m := range media {
		if m.attached {
			attached = append(attached, map[string]string{"mimeType": m.mime, "data": m.data})
		}
	}
	images, err = json.Marshal(attached)
	return images, legend, cost, err
}

// foldLegend writes one line per image and audio, in transcript order,
// naming the attached image it is or saying that it is not shown.
func foldLegend(media []foldMedia, count int) string {
	var b strings.Builder
	images, audio := 0, false
	for _, m := range media {
		if m.data == "" {
			audio = true
		} else {
			images++
		}
	}
	b.WriteString("<<<MEDIA (written by the host)\n")
	switch {
	case images == 0:
	case count == 0:
		fmt.Fprintf(&b, "None of the %d images of the transcript is attached to this request. Do not describe or infer the content of any image.\n", images)
	default:
		fmt.Fprintf(&b, "%d of the %d images of the transcript are attached to this request as images 1 to %d, in transcript order. Only these are visible to you; do not describe or infer the content of an image marked not shown.\n", count, images, count)
	}
	if audio {
		b.WriteString("Audio is never attached; only its metadata is given. Do not infer its content.\n")
	}
	ordinal := 0
	for _, m := range media {
		switch {
		case m.data == "":
			fmt.Fprintf(&b, "[m%d] audio (audio/wav, %d s, %d bytes): not attached\n", m.id, m.seconds, m.decoded)
		case m.attached:
			ordinal++
			fmt.Fprintf(&b, "[m%d] image %d of %d (%s): attached image %d\n", m.id, m.n, m.of, m.mime, ordinal)
		default:
			fmt.Fprintf(&b, "[m%d] image %d of %d (%s): not shown\n", m.id, m.n, m.of, m.mime)
		}
	}
	b.WriteString("MEDIA>>>")
	return b.String()
}
