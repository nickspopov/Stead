package context

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/store"
)

const (
	// maxFoldImages is the provider bridge's image limit for one user row,
	// the row a summary call carries its images on.
	maxFoldImages = 10
	// maxFoldEncodedBytes caps the base64 of a summary call's images
	// independently of the bridge request limit.
	maxFoldEncodedBytes = 12 << 20
)

// foldMedia is one attached image, the audio or the images of one tool result
// of a fold's transcript; only the first is ever attached.
type foldMedia struct {
	id       int64
	row      int
	n, of    int
	mime     string
	data     string
	decoded  int
	tokens   int
	seconds  int
	tool     string
	attached bool
}

// foldImages selects the images that people attached within count, transport
// and token limits, the newest message first. What tools showed was working
// material: the text and calls around it are remembered, not its pixels.
// The legend maps every item to a source, including explicit omissions.
// Payloads are sent in transcript order, independently of selection order.
func foldImages(messages []store.Message, maxBytes, maxTokens int, cfg Config) (images json.RawMessage, legend string, cost int, err error) {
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
		if len(stored) == 0 {
			continue
		}
		if m.Role == "tool" {
			kind := "image(s)"
			if video, _ := VideoFrames(m, len(stored)); video != "" {
				kind = "video frame(s)"
			}
			media = append(media, foldMedia{row: row, id: m.ID, of: len(stored), tool: kind})
			continue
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
			item := foldMedia{row: row, id: m.ID, n: i + 1, of: len(stored), mime: image.MIME, data: image.Data, decoded: len(data)}
			if cfg.ProjectMedia != nil {
				fitted, mime, changed := hostfiles.HistoryImage(data, item.mime)
				if changed && fitted == nil {
					item.data = ""
				} else if changed {
					data = fitted
					item.mime = mime
					item.data = base64.StdEncoding.EncodeToString(data)
					item.decoded = len(data)
				}
			}
			item.tokens = imageCost(data, cfg)
			media = append(media, item)
		}
	}
	if len(media) == 0 {
		return nil, "", 0, nil
	}
	maxBytes = min(maxBytes, MaxImageBytes)
	count, decoded, encoded, tokens := 0, 0, 0, 0
	var picked []int
	for _, i := range newestFirst(media) {
		m := &media[i]
		if m.data == "" || m.decoded > hostfiles.MaxImageBytes || decoded+m.decoded > maxBytes || encoded+len(m.data) > maxFoldEncodedBytes || tokens+m.tokens > maxTokens {
			continue
		}
		m.attached = true
		tokens += m.tokens
		decoded += m.decoded
		encoded += len(m.data)
		count++
		picked = append(picked, i)
		if count == maxFoldImages {
			break
		}
	}
	for {
		legend = foldLegend(media, count)
		cost = textTokens(len(legend)) + tokens
		if cost <= maxTokens {
			break
		}
		if count == 0 {
			return nil, "", 0, fmt.Errorf("the media legend of [m%d] to [m%d] takes %d tokens, over %d: %w", messages[0].ID, messages[len(messages)-1].ID, cost, maxTokens, ErrBudget)
		}
		// Remove the lowest-priority image: the oldest one attached.
		i := picked[count-1]
		tokens -= media[i].tokens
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
	images, audio, tools := 0, false, false
	for _, m := range media {
		switch {
		case m.of == 0:
			audio = true
		case m.tool != "":
			tools = true
		default:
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
	if tools {
		b.WriteString("Images from tools are never attached; do not describe or infer their content beyond what the transcript says.\n")
	}
	if audio {
		b.WriteString("Audio is never attached; only its metadata is given. Do not infer its content.\n")
	}
	ordinal := 0
	for _, m := range media {
		switch {
		case m.of == 0:
			fmt.Fprintf(&b, "[m%d] audio (audio/wav, %d s, %d bytes): not attached\n", m.id, m.seconds, m.decoded)
		case m.tool != "":
			fmt.Fprintf(&b, "[m%d] %d %s from a tool: not shown\n", m.id, m.of, m.tool)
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

// VideoFrames returns the source and frame times, in seconds, of a row that
// is one page of a video with count frames, else no source. Only a structured host result can identify a video page. Ordinary image
// batches and text printed by a Python cell are not timing evidence.
func VideoFrames(msg store.Message, count int) (string, []float64) {
	if msg.Role != "tool" || msg.ToolName != "python_repl" || msg.ToolCallID == "" {
		return "", nil
	}
	var result struct {
		Media struct {
			Kind  string     `json:"kind"`
			Ref   string     `json:"source_ref"`
			Times []*float64 `json:"frame_timestamps"`
		} `json:"media"`
	}
	if json.Unmarshal([]byte(msg.Text), &result) != nil {
		return "", nil
	}
	m := result.Media
	if m.Kind != "video" || !strings.HasPrefix(m.Ref, "sediment://file_") || len(m.Times) != count {
		return "", nil
	}
	times := make([]float64, count)
	for i, v := range m.Times {
		if v == nil || *v < 0 {
			return "", nil
		}
		times[i] = *v
	}
	return m.Ref, times
}

// newestFirst orders the attachable images: the newest message first, the
// images of one message in their order.
func newestFirst(media []foldMedia) []int {
	var order []int
	for end := len(media); end > 0; {
		start := end - 1
		for start > 0 && media[start-1].row == media[end-1].row {
			start--
		}
		for i := start; i < end; i++ {
			if media[i].n > 0 {
				order = append(order, i)
			}
		}
		end = start
	}
	return order
}
