package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func shadePNG(t *testing.T, shade uint8) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 8, 6))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func imageRow(shades ...string) json.RawMessage {
	var items []map[string]string
	for _, data := range shades {
		items = append(items, map[string]string{"mimeType": "image/png", "data": data})
	}
	raw, _ := json.Marshal(items)
	return raw
}

// One long Resident run looks at more images than a request keeps. On the wire
// the latest is always there and early ones are labels; recall.image from
// Python then shows an early one again, byte for byte and named as history,
// and nothing was folded on the way.
func TestResidentRecallsAHiddenImageThroughPython(t *testing.T) {
	ctx := context.Background()
	const looks = 12
	dir := t.TempDir()
	want := map[int]string{}
	for n := 1; n <= looks; n++ {
		want[n] = shadePNG(t, uint8(n*10))
		data, _ := base64.StdEncoding.DecodeString(want[n])
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.png", n)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var e *Engine
	var id string
	var requests []provider.Request
	hidden := func() store.Message {
		rows, err := e.Store.Messages(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			if m.Role == "tool" {
				return m
			}
		}
		t.Fatal("no tool result")
		return store.Message{}
	}
	folds := 0
	e = residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		switch n := len(requests); {
		case n <= looks:
			return provider.Result{Text: fmt.Sprintf("Look %d.", n), ToolCalls: []provider.ToolCall{reviewCell(fmt.Sprint("look", n), fmt.Sprintf("import stead\nstead.attach_image(%q)", filepath.Join(dir, fmt.Sprintf("%d.png", n))))}}, nil
		case n == looks+1:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("again", fmt.Sprintf("print(stead.recall.image(%d))", hidden().ID))}}, nil
		}
		return provider.Result{Text: "Same as before."}, nil
	}), func(context.Context, string) (string, error) { folds++; return "fold", nil })
	e.Models = []provider.Model{{Provider: "test", ID: "test", ContextWindow: 12000, Input: []string{"text", "image"}}}
	manager, err := contextmanager.New(&stepMemory{revision: "rev-1"}, e.Store, nil, contextmanager.Config{ContextTokens: 200000, Model: "test/test"})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	if id, err = e.Store.CreateResident(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "Look at the views."); err != nil {
		t.Fatal(err)
	}
	if len(requests) != looks+2 || folds != 0 {
		t.Fatalf("%d requests, %d folds", len(requests), folds)
	}
	for n := 1; n <= looks; n++ {
		messages := requests[n].Messages
		if last := messages[len(messages)-1]; last.Role != "tool" || !strings.Contains(string(last.Images), want[n]) {
			t.Fatalf("request %d lacks the latest view", n+1)
		}
	}
	original := hidden()
	early := requests[looks].Messages[3]
	if early.Role != "tool" || len(early.Images) != 0 || !strings.HasPrefix(early.Text, original.Text) || !strings.Contains(early.Text, fmt.Sprintf("stead.recall.image(%d, index)", original.ID)) {
		t.Fatalf("early view on the wire: %+v", early)
	}
	if !strings.Contains(string(original.Images), want[1]) {
		t.Fatal("history lost the original")
	}
	messages := requests[looks+1].Messages
	again := messages[len(messages)-1]
	if !strings.Contains(string(again.Images), want[1]) || strings.Contains(again.Text, want[1]) || !strings.Contains(again.Text, fmt.Sprintf(`"media":{"images":[{"message_id":%d,"index":1,"of":1,"role":"tool","kind":"image","mime_type":"image/png"}],"kind":"recalled"}`, original.ID)) {
		t.Fatalf("recalled view: %q", again.Text)
	}
}

// recall.image reads images only, within the caller's reading scope and the
// cell's limits: audio is refused, a stored video frame is named as one with
// its time, and the provider that can upload a video is never asked.
func TestRecallImageScopeKindsAndLimits(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	viewer := &mediaProviderFake{}
	e.Provider = viewer
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"brief","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := shadePNG(t, 1), shadePNG(t, 2), shadePNG(t, 3)
	audio, _ := json.Marshal(mediaAudio{MimeType: "audio/wav", Data: base64.StdEncoding.EncodeToString(mediaWAV())})
	add := func(conversation string, rows ...store.Message) []int64 {
		t.Helper()
		ids, err := e.Store.AppendBatch(ctx, conversation, rows)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	ids := add(parent,
		store.Message{Role: "user", Text: "two photos", Images: imageRow(a, b), Source: store.Source{Kind: "owner"}},
		store.Message{Role: "assistant", ToolCallID: "v", ToolName: "python_repl", Arguments: `{"code":"view()"}`},
		store.Message{Role: "tool", ToolCallID: "v", ToolName: "python_repl", Text: `{"media":{"kind":"video","source_ref":"sediment://file_clip","frame_timestamps":[4,4.5]}}`, Images: imageRow(c, a), Audio: audio},
		store.Message{Role: "assistant", ToolCallID: "w", ToolName: "python_repl", Arguments: `{"code":"listen()"}`},
		store.Message{Role: "tool", ToolCallID: "w", ToolName: "python_repl", Text: `{"media":{"kind":"audio"}}`, Audio: audio})
	own := add(none.ID, store.Message{Role: "user", Text: "own", Images: imageRow(b)})[0]
	call := func(conversation string, capture *cellImages, args string) (string, error) {
		raw, err := e.capability(context.WithValue(ctx, cellImagesKey{}, capture), conversation, "recall.image", json.RawMessage(args))
		if strings.Contains(string(raw), a) || strings.Contains(string(raw), c) {
			t.Fatal("image bytes in the result")
		}
		return string(raw), err
	}
	cell := &cellImages{vision: true, media: true}
	if raw, err := call(parent, cell, fmt.Sprintf(`{"message_id":%d,"index":2}`, ids[0])); err != nil || !strings.Contains(raw, `"index":2,"of":2,"role":"user","kind":"image"`) {
		t.Fatalf("%s %v", raw, err)
	}
	if raw, err := call(parent, cell, fmt.Sprintf(`{"message_id":%d,"index":2}`, ids[2])); err != nil || !strings.Contains(raw, `"kind":"video_frame"`) || !strings.Contains(raw, `"frame_seconds":4.5`) {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := call(parent, cell, fmt.Sprintf(`{"message_id":%d}`, ids[0])); err == nil || !strings.Contains(err.Error(), "at most 2 images") {
		t.Fatalf("third image: %v", err)
	}
	kept, err := cell.snapshot()
	if err != nil || !bytes.Equal(kept, imageRow(b, a)) {
		t.Fatalf("captured %d bytes, %v", len(kept), err)
	}
	if _, note := cell.taken(); len(note.(map[string]any)["images"].([]recalledImage)) != 2 {
		t.Fatalf("note %v", note)
	}
	for _, bad := range []struct {
		conversation, args, want string
		capture                  *cellImages
	}{
		{parent, fmt.Sprintf(`{"message_id":%d}`, ids[4]), "has no images", &cellImages{vision: true, media: true}},
		{parent, fmt.Sprintf(`{"message_id":%d,"index":3}`, ids[0]), "images 1 to 2", &cellImages{vision: true}},
		{parent, fmt.Sprintf(`{"message_id":%d,"index":0}`, ids[0]), "images 1 to 2", &cellImages{vision: true}},
		{parent, `{"message_id":999999}`, "not found", &cellImages{vision: true}},
		{parent, fmt.Sprintf(`{"message_id":%d,"upload":true}`, ids[2]), "upload", &cellImages{vision: true}},
		{parent, fmt.Sprintf(`{"message_id":%d}`, ids[0]), "image input", &cellImages{}},
		{none.ID, fmt.Sprintf(`{"message_id":%d}`, ids[0]), "memory none", &cellImages{vision: true}},
	} {
		if _, err := call(bad.conversation, bad.capture, bad.args); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: %v, want %q", bad.args, err, bad.want)
		}
		if len(bad.capture.images) != 0 || len(bad.capture.recalled) != 0 {
			t.Errorf("%s left an image", bad.args)
		}
	}
	if _, err := call(none.ID, &cellImages{vision: true}, fmt.Sprintf(`{"message_id":%d}`, own)); err != nil {
		t.Fatal(err)
	}
	if len(viewer.requests) != 0 {
		t.Fatalf("the video provider was asked: %v", viewer.requests)
	}
}
