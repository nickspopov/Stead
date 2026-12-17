package context

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func TestResidentMediaAcrossAcceptedSteps(t *testing.T) {
	ctx := t.Context()
	db, id, _ := residentStore(t, 0)
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 320, 240))); err != nil {
		t.Fatal(err)
	}
	item := map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(data.Bytes())}
	photo, _ := json.Marshal([]any{item})
	page, _ := json.Marshal([]any{item, item, item})
	wav := wavFixture(32000, 0)
	messages := []store.Message{{Role: "user", Text: "photo", Images: photo, Source: store.Source{Kind: "owner"}}, {Role: "assistant", ToolName: "python_repl", ToolCallID: "v", Arguments: `{"code":"frames()"}`}, {Role: "tool", ToolCallID: "v", Images: page, Audio: audioField(wav), Text: "page"}}
	if _, err := db.AppendBatch(ctx, id, messages); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Model: "openai-codex/gpt-6.3-astra", ImageTokens: 4096, ContextTokens: 300000}
	source := &fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "memory"}}
	newManager := func() *Manager {
		m, err := NewWithResolver(source, db, func(_ context.Context, _ string) (Config, SummarizeFunc, error) { return cfg, nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	build := func(m *Manager) Assembly {
		t.Helper()
		a, err := m.BuildStep(ctx, id, "base", store.DefaultResidentSettings())
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	m := newManager()
	cold := build(m)
	b := cold.Manifest.Budget
	const each = (320*240+749)/750 + imageFramingTokens
	if b.MediaTokens != 4*each+32 || b.ImageBytes != 4*data.Len()+len(wav) {
		t.Fatalf("cold: %+v", b)
	}
	if err := cold.RecordResidentUsage(id, cfg.Model, 2200); err != nil {
		t.Fatal(err)
	}
	if err := db.PutStates(ctx, cold.Accept); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, id, store.Message{Role: "assistant", Text: "ok"}); err != nil {
		t.Fatal(err)
	}
	warm := build(m)
	after := build(newManager())
	if warm.Manifest.Budget != after.Manifest.Budget || warm.Manifest.Budget.EstimateBasis != "usage" || warm.Manifest.Budget.Level() != 2206 {
		t.Fatalf("usage counted twice or restart differed: %+v / %+v", warm.Manifest.Budget, after.Manifest.Budget)
	}
	_, legend, cost, err := foldImages(messages, MaxImageBytes, 10000, cfg)
	if err != nil || cost != 4*each+textTokens(len(legend)) {
		t.Fatalf("fold cost=%d %v", cost, err)
	}
	// Simulate an accepted receipt priced at the former fixed reserve.
	old := cold.Manifest
	old.Budget.MediaTokens = 4*4096 + 32
	old.Budget.ByteInputTokens += old.Budget.MediaTokens - b.MediaTokens
	old.Budget.EstimatedInputTokens = old.Budget.ByteInputTokens
	raw, _ := json.Marshal(projection{Manifest: old})
	if err := db.PutState(ctx, "context:projection:"+id, raw); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("q", 30000)}); err != nil {
		t.Fatal(err)
	}
	repriced := build(m).Manifest
	if repriced.Budget.EstimateBasis != "bytes" || repriced.Budget.Level() < 10000+b.Level() || repriced.Resolution.Tokens < repriced.Budget.Level() {
		t.Fatalf("old media price hid growth: %+v", repriced.Budget)
	}
	cfg.Model = "fixture/other"
	cfg.ProjectMedia = func(r store.Message) (store.Message, error) {
		if r.Role == "tool" {
			r.Images = photo
			r.Audio = nil
		}
		return r, nil
	}
	changed := build(m).Manifest.Budget
	if changed.EstimateBasis != "bytes" || changed.MediaTokens != 2*cfg.ImageTokens || changed.ImageBytes != b.ImageBytes {
		t.Fatalf("stale model price or lost byte guard: %+v", changed)
	}
}

func TestFoldRevisitedVideoTimeRetainsDetailAndOriginalSlot(t *testing.T) {
	page := func(id int64, side int, at ...float64) store.Message {
		var raw bytes.Buffer
		if err := png.Encode(&raw, image.NewGray(image.Rect(0, 0, side, side))); err != nil {
			t.Fatal(err)
		}
		var images []map[string]string
		for range at {
			images = append(images, map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(raw.Bytes())})
		}
		payload, _ := json.Marshal(images)
		text, _ := json.Marshal(map[string]any{"media": map[string]any{"kind": "video", "source_ref": "sediment://file_fixture", "frame_timestamps": at}})
		return store.Message{Role: "tool", ToolName: "python_repl", ToolCallID: fmt.Sprint(id), ID: id, Images: payload, Text: string(text)}
	}
	rows := []store.Message{page(1, 32, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19), page(2, 32, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9), page(3, 256, 11), page(4, 32, 11)}
	raw, legend, _, err := foldImages(rows, MaxImageBytes, 10000, Config{ImageTokens: 100, FoldImages: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"[m1] frame index 9 of 10 (zero-based), 19s (image/png): attached", "[m2] frame index 0 of 10 (zero-based), 0s (image/png): attached", "[m3] frame index 0 of 1 (zero-based), 11s (image/png): attached image 10", "[m4] frame index 0 of 1 (zero-based), 11s (image/png): not shown"} {
		if !strings.Contains(legend, part) {
			t.Fatalf("missing %q: %s", part, legend)
		}
	}
	var got, want []json.RawMessage
	json.Unmarshal(raw, &got)
	json.Unmarshal(rows[2].Images, &want)
	if len(got) != 10 || !bytes.Equal(got[9], want[0]) {
		t.Fatal("wrong image in the detail slot")
	}
}

func TestResidentCheapVideoPagesRespectTransport(t *testing.T) {
	ctx := t.Context()
	db, id, _ := residentStore(t, 0)
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 443, 360))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	var frames []map[string]string
	for range 10 {
		frames = append(frames, map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(buf.Bytes())})
	}
	page, _ := json.Marshal(frames)
	rows := []store.Message{{Role: "user", Text: strings.Repeat("q", 13000), Source: store.Source{Kind: "owner"}}}
	for i := range 3 {
		call := fmt.Sprint(i)
		rows = append(rows, store.Message{Role: "assistant", Text: "Checking."}, store.Message{Role: "assistant", ToolName: "python_repl", ToolCallID: call, Arguments: `{"code":"frames()"}`}, store.Message{Role: "tool", ToolCallID: call, Images: page, Text: "page"})
	}
	ids, err := db.AppendBatch(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Model: "openai-codex/gpt-6.3-astra", FoldImages: true, ContextTokens: 400000}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "memory"}}, db, (&fakeFolds{}).summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a, err := m.BuildStep(ctx, id, "base", store.DefaultResidentSettings())
		if err != nil {
			t.Fatal(err)
		}
		b := a.Manifest.Budget
		if b.ImageBytes != 20*buf.Len() || b.MediaTokens != 20*imageEstimate(cfg.Model, 443, 360, 4096) || len(a.Manifest.Folds) != 1 {
			t.Fatalf("wrong layout: %+v", b)
		}
		f, err := db.Summary(ctx, a.Manifest.Folds[0])
		if err != nil || f.FromID != ids[1] || f.ThroughID != ids[3] {
			t.Fatalf("wrong page folded: %+v", f)
		}
	}
}

func TestFoldPricesFittedLegacyImage(t *testing.T) {
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&data, image.NewGray(image.Rect(0, 0, 2400, 1200))); err != nil {
		t.Fatal(err)
	}
	field, _ := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(data.Bytes())}})
	cfg := Config{Model: "openai-codex/gpt-6.3-astra", ImageTokens: 4096, FoldImages: true, ProjectMedia: func(m store.Message) (store.Message, error) { return m, nil }}
	raw, legend, cost, err := foldImages([]store.Message{{ID: 1, Role: "user", Images: field}}, MaxImageBytes, 10000, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var items []struct {
		Data string `json:"data"`
	}
	if err = json.Unmarshal(raw, &items); err != nil || len(items) != 1 {
		t.Fatalf("attachment missing: %v", err)
	}
	payload, err := base64.StdEncoding.DecodeString(items[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	dim, err := png.DecodeConfig(bytes.NewReader(payload))
	if err != nil || dim.Width != 1568 || dim.Height != 784 || cost != textTokens(len(legend))+imageEstimate(cfg.Model, 1568, 784, 4096) {
		t.Fatalf("wrong fitted price: %+v %d %v", dim, cost, err)
	}
}
