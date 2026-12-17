package context

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	stdimage "image"
	"sort"
	"strings"

	"github.com/nickspopov/stead/internal/hostfiles"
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
	pixels   int
	video    string
	at       float64
	row      int
	id       int64
	n, of    int
	mime     string
	data     string
	decoded  int
	tokens   int
	seconds  int
	attached bool
}

// foldImages selects native images within count, transport and token limits.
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
		video, stamps := videoTimes(m, len(stored))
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
			if video != "" {
				item.video = video
				item.at = stamps[i]
			}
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
			if item.video != "" && item.data != "" {
				if size, _, err := stdimage.DecodeConfig(bytes.NewReader(data)); err == nil && size.Width <= hostfiles.MaxImageSide && size.Height <= hostfiles.MaxImageSide {
					item.pixels = size.Width * size.Height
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
	for _, i := range mediaOrder(media) {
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
		// Remove the lowest-priority image, not the earliest frame.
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
	images, audio := 0, false
	for _, m := range media {
		if m.of == 0 {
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
		case m.of == 0:
			fmt.Fprintf(&b, "[m%d] audio (audio/wav, %d s, %d bytes): not attached\n", m.id, m.seconds, m.decoded)
		case m.video != "":
			fmt.Fprintf(&b, "[m%d] frame index %d of %d (zero-based), %gs (%s): ", m.id, m.n-1, m.of, m.at, m.mime)
			if m.attached {
				ordinal++
				fmt.Fprintf(&b, "attached image %d\n", ordinal)
			} else {
				b.WriteString("not shown\n")
			}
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

// Only a structured host result can identify a video page. Ordinary image
// batches and text printed by a Python cell are not timing evidence.
func videoTimes(msg store.Message, count int) (string, []float64) {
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

// Group pages by source, not by their position in the transcript. Share
// slots between photos and videos, and bisect each timeline breadth-first.
func mediaOrder(media []foldMedia) []int {
	groups := map[string][]int{}
	var sources []string
	for end := len(media); end > 0; {
		start := end - 1
		for start > 0 && media[start-1].row == media[end-1].row {
			start--
		}
		for i := start; i < end; i++ {
			m := media[i]
			if m.of == 0 {
				continue
			}
			if _, ok := groups[m.video]; !ok {
				sources = append(sources, m.video)
			}
			groups[m.video] = append(groups[m.video], i)
		}
		end = start
	}
	for _, source := range sources {
		indices := groups[source]
		if source == "" || len(indices) < 2 {
			continue
		}
		// A later inspection can revisit an earlier instant in more detail.
		// Use the largest frame for that instant first, and retain every
		// duplicate as a separate fallback with its own source coordinate.
		sort.SliceStable(indices, func(i, j int) bool {
			a, b := media[indices[i]], media[indices[j]]
			if a.at == b.at {
				return a.pixels > b.pixels
			}
			return a.at < b.at
		})
		var points, duplicates, detail []int
		for i, idx := range indices {
			if i > 0 && media[idx].at == media[indices[i-1]].at {
				duplicates = append(duplicates, idx)
				continue
			}
			points = append(points, idx)
			if i+1 < len(indices) && media[idx].at == media[indices[i+1]].at {
				detail = append(detail, idx)
			}
		}
		last := len(points) - 1
		var ordered []int
		seen := map[int]bool{}
		add := func(idx int) {
			if !seen[idx] {
				seen[idx] = true
				ordered = append(ordered, idx)
			}
		}
		add(points[0])
		add(points[last])
		add(points[last/2])
		for _, idx := range detail {
			add(idx)
		}
		ranges := [][2]int{{0, last}}
		for len(ranges) > 0 {
			lo, hi := ranges[0][0], ranges[0][1]
			ranges = ranges[1:]
			if hi-lo <= 1 {
				continue
			}
			mid := (lo + hi) / 2
			add(points[mid])
			ranges = append(ranges, [2]int{lo, mid}, [2]int{mid, hi})
		}
		ordered = append(ordered, duplicates...)
		groups[source] = ordered
	}
	var order []int
	for len(sources) > 0 {
		next := sources[:0]
		for _, source := range sources {
			items := groups[source]
			order = append(order, items[0])
			if len(items) > 1 {
				groups[source] = items[1:]
				next = append(next, source)
			}
		}
		sources = next
	}
	return order
}
