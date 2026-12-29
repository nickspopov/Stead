package context

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// imagesJSON is a message's images: one PNG-typed image per size, each of
// that many decoded bytes of its own fill.
func imagesJSON(fill byte, sizes ...int) json.RawMessage {
	images := make([]map[string]string, len(sizes))
	for i, size := range sizes {
		images[i] = map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill + byte(i)}, size))}
	}
	raw, _ := json.Marshal(images)
	return raw
}

func decodedImages(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var images []struct {
		MIME string `json:"mimeType"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &images); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(images))
	for i, image := range images {
		data, _ := base64.StdEncoding.DecodeString(image.Data)
		out[i] = fmt.Sprintf("%c%d", data[0], len(data))
	}
	return out
}

func TestFoldImagesMapsAttachedImagesInTranscriptOrder(t *testing.T) {
	wav, _ := json.Marshal(map[string]string{"mimeType": "audio/wav", "data": base64.StdEncoding.EncodeToString(wavFixture(64000, 0))})
	messages := []store.Message{
		{ID: 3, Role: "user", Text: "two", Images: imagesJSON('a', 100, 200)},
		{ID: 4, Role: "assistant", Text: "seen"},
		{ID: 7, Role: "tool", Text: "frame", Images: imagesJSON('c', 300), Audio: wav},
	}
	images, legend, cost, err := foldImages(messages, MaxImageBytes, 100_000, Config{ImageTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(decodedImages(t, images), " "); got != "a100 b200 c300" {
		t.Fatalf("attached = %s", got)
	}
	want := "3 of the 3 images of the transcript are attached to this request as images 1 to 3, in transcript order. Only these are visible to you; do not describe or infer the content of an image marked not shown.\n" +
		"Audio is never attached; only its metadata is given. Do not infer its content.\n" +
		"[m3] image 1 of 2 (image/png): attached image 1\n" +
		"[m3] image 2 of 2 (image/png): attached image 2\n" +
		"[m7] audio (audio/wav, 2 s, 64044 bytes): not attached\n" +
		"[m7] image 1 of 1 (image/png): attached image 3\n"
	if legend != "<<<MEDIA (written by the host)\n"+want+"MEDIA>>>" {
		t.Fatalf("legend:\n%s", legend)
	}
	if cost != textTokens(len(legend))+3*1000 {
		t.Fatalf("cost = %d", cost)
	}
}

// Newest messages first, a message's images in order, and an image that does
// not fit is skipped while older smaller ones may still be attached.
func TestFoldImagesKeepsNewestThatFitAndNamesTheRest(t *testing.T) {
	messages := []store.Message{
		{ID: 1, Role: "user", Images: imagesJSON('a', 1000)},
		{ID: 2, Role: "user", Images: imagesJSON('b', 5000)},
		{ID: 3, Role: "user", Images: imagesJSON('c', 3000, 1500)},
	}
	images, legend, _, err := foldImages(messages, 5600, 100_000, Config{ImageTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(decodedImages(t, images), " "); got != "a1000 c3000 d1500" {
		t.Fatalf("attached = %s", got)
	}
	for _, line := range []string{"[m1] image 1 of 1 (image/png): attached image 1\n", "[m2] image 1 of 1 (image/png): not shown\n", "[m3] image 1 of 2 (image/png): attached image 2\n", "[m3] image 2 of 2 (image/png): attached image 3\n", "3 of the 4 images"} {
		if !strings.Contains(legend, line) {
			t.Fatalf("legend lacks %q:\n%s", line, legend)
		}
	}

	var many []store.Message
	for i := range 12 {
		many = append(many, store.Message{ID: int64(i + 1), Role: "user", Images: imagesJSON('a', 10)})
	}
	images, legend, _, err = foldImages(many, MaxImageBytes, 100_000, Config{ImageTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(decodedImages(t, images)); n != maxFoldImages || !strings.Contains(legend, "[m2] image 1 of 1 (image/png): not shown\n[m3] image 1 of 1 (image/png): attached image 1\n") {
		t.Fatalf("attached %d of 12:\n%s", n, legend)
	}
}

func TestFoldImagesByteCaps(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int
		bytes int
	}{
		{"decoded MaxImageBytes over a larger budget", 4<<20 + 1, 1 << 30},
		// 9.9 MB decoded fit MaxImageBytes; their 13.2 MB of base64 do not fit 12 MiB.
		{"encoded 12 MiB under the decoded cap", 3_300_000, MaxImageBytes},
	} {
		images, legend, _, err := foldImages([]store.Message{{ID: 1, Role: "user", Images: imagesJSON('a', tc.size, tc.size, tc.size)}}, tc.bytes, 1_000_000, Config{ImageTokens: 10})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(decodedImages(t, images)); n != 2 || !strings.Contains(legend, "[m1] image 3 of 3 (image/png): not shown\n") {
			t.Fatalf("%s: attached %d:\n%s", tc.name, n, legend)
		}
	}
}

// The legend is charged with the images: an image that fits alone gives way
// when the legend does not fit beside it, and a legend that cannot fit fails.
func TestFoldImagesChargesLegend(t *testing.T) {
	messages := []store.Message{
		{ID: 1, Role: "user", Images: imagesJSON('a', 10)},
		{ID: 2, Role: "user", Images: imagesJSON('b', 10)},
	}
	_, all, _, err := foldImages(messages, MaxImageBytes, 100_000, Config{ImageTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	images, legend, cost, err := foldImages(messages, MaxImageBytes, 2000+textTokens(len(all))-1, Config{ImageTokens: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(decodedImages(t, images), " "); got != "b10" || cost != textTokens(len(legend))+1000 || !strings.Contains(legend, "[m1] image 1 of 1 (image/png): not shown\n") {
		t.Fatalf("attached %s, cost %d:\n%s", got, cost, legend)
	}
	if _, _, _, err := foldImages(messages, MaxImageBytes, 10, Config{ImageTokens: 1000}); !errors.Is(err, ErrBudget) {
		t.Fatalf("err = %v", err)
	}
}

func TestFoldImagesWithoutImagesAndInvalid(t *testing.T) {
	images, legend, cost, err := foldImages([]store.Message{{ID: 1, Role: "user", Text: "hi"}}, MaxImageBytes, 100, Config{ImageTokens: 10})
	if images != nil || legend != "" || cost != 0 || err != nil {
		t.Fatalf("%s %q %d %v", images, legend, cost, err)
	}
	images, legend, _, err = foldImages([]store.Message{{ID: 1, Role: "user", Images: imagesJSON('a', 10)}}, 0, 100_000, Config{ImageTokens: 10})
	if images != nil || err != nil || !strings.Contains(legend, "None of the 1 images of the transcript is attached") {
		t.Fatalf("%s %v:\n%s", images, err, legend)
	}
	for _, raw := range []string{`[{"mimeType":"image/svg+xml","data":"AA=="}]`, `[{"mimeType":"image/png","data":"AA"}]`, `[{"mimeType":"image/png","data":""}]`} {
		if _, _, _, err := foldImages([]store.Message{{ID: 1, Role: "user", Images: json.RawMessage(raw)}}, MaxImageBytes, 100_000, Config{ImageTokens: 10}); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestFoldSamplesVideoPagesAlongsidePhotos(t *testing.T) {
	rows := []store.Message{{ID: 1, Role: "user", Images: imagesJSON('p', 25, 26)}}
	for page := 0; page < 10; page++ {
		var stamps []float64
		var sizes []int
		for frame := 0; frame < 10; frame++ {
			stamps = append(stamps, float64(page*10+frame)/2)
			sizes = append(sizes, 100+page*10+frame)
		}
		text, _ := json.Marshal(map[string]any{"media": map[string]any{"kind": "video", "source_ref": "sediment://file_fixture", "frame_timestamps": stamps}})
		rows = append(rows, store.Message{ID: int64(page + 2), Role: "tool", ToolName: "python_repl", ToolCallID: fmt.Sprint(page), Text: string(text), Images: imagesJSON('a', sizes...)})
	}
	images, legend, _, err := foldImages(rows, MaxImageBytes, 10000, Config{ImageTokens: 100, FoldImages: true})
	if err != nil {
		t.Fatal(err)
	}
	attached := decodedImages(t, images)
	if len(attached) != 10 || attached[0] != "p25" || attached[1] != "q26" || attached[2] != "a100" || attached[9] != "j199" || strings.Count(legend, "not shown\n") != 92 {
		t.Fatalf("attachment order %v", attached)
	}
	for _, s := range []string{"[m1] image 2 of 2 (image/png): attached image 2", "[m2] frame index 0 of 10 (zero-based), 0s (image/png): attached image 3", "[m6] frame index 9 of 10 (zero-based), 24.5s (image/png): attached image", "[m11] frame index 9 of 10 (zero-based), 49.5s (image/png): attached image 10", "[m2] frame index 1 of 10 (zero-based), 0.5s (image/png): not shown"} {
		if !strings.Contains(legend, s) {
			t.Fatalf("missing %s", s)
		}
	}
	if strings.Contains(legend, "sediment://") {
		t.Fatal("source reference escaped into legend")
	}
}
