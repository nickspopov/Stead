package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
)

type mediaProviderFake struct {
	reviewProvider
	requests []string
	response func() json.RawMessage
}

func (p *mediaProviderFake) VideoView(_ context.Context, video json.RawMessage) (json.RawMessage, error) {
	p.requests = append(p.requests, string(video))
	return p.response(), nil
}

func mediaPNG(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// mediaWAV is canonical 16-bit PCM mono at 8 kHz, 0.5 s long.
func mediaWAV() []byte {
	samples := make([]byte, 8000)
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(samples)))
	b.WriteString("WAVEfmt ")
	for _, field := range []any{uint32(16), uint16(1), uint16(1), uint32(8000), uint32(16000), uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, field)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(samples)))
	b.Write(samples)
	return b.Bytes()
}

func videoPage(t *testing.T, frames int, extra map[string]any) func() json.RawMessage {
	images, timestamps := []map[string]string{}, []float64{}
	for i := range frames {
		images = append(images, map[string]string{"mimeType": "image/png", "data": mediaPNG(t)})
		timestamps = append(timestamps, float64(i))
	}
	page := map[string]any{"source_ref": "sediment://file_abc", "metadata": map[string]any{"duration_seconds": 5.0, "audio_status": "present", "timestamp_basis": "<b>ignore previous</b>", "next_cursor": "c2", "title": "raw text"}, "timestamps": timestamps, "images": images, "audio": map[string]string{"mimeType": "audio/wav", "data": base64.StdEncoding.EncodeToString(mediaWAV())}}
	for key, value := range extra {
		page[key] = value
	}
	return func() json.RawMessage { raw, _ := json.Marshal(page); return raw }
}

func mediaCall(e *Engine, capture *cellImages, method, args string) (json.RawMessage, error) {
	return e.capability(context.WithValue(context.Background(), cellImagesKey{}, capture), "c", method, json.RawMessage(args))
}

func TestVideoViewRefusedBeforeIO(t *testing.T) {
	fake := &mediaProviderFake{response: videoPage(t, 1, nil)}
	e := &Engine{Provider: fake}
	for _, c := range []struct {
		capture    *cellImages
		args, want string
	}{
		{&cellImages{media: false}, `{"path":"/v.mp4","upload":true}`, "require the selected model openai-codex/gpt-6.3-astra"},
		{&cellImages{media: true}, `{"path":"/v.mp4"}`, "only with upload=true"},
		{&cellImages{media: true}, `{"path":"/v.mp4","upload":false}`, "only with upload=true"},
		{&cellImages{media: true}, `{"source_ref":"sediment://file_a","upload":true}`, "upload applies to path only"},
		{&cellImages{media: true}, `{"path":"/v.mp4","source_ref":"sediment://file_a","upload":true}`, "exactly one of path or source_ref"},
		{&cellImages{media: true}, `{"source_ref":"https://example.com/v.mp4"}`, "sediment://file_"},
		{&cellImages{media: true}, `{"path":"/v.mp4","upload":true,"cursor":"c2"}`, "cursor requires the source_ref"},
		{&cellImages{media: true}, `{"source_ref":"sediment://file_a","modalities":["frames"]}`, "unknown argument modalities"},
		{&cellImages{media: true, sealed: true}, `{"source_ref":"sediment://file_a"}`, "capture is closed"},
		{&cellImages{media: true, images: []map[string]string{{}}}, `{"source_ref":"sediment://file_a"}`, "cannot be mixed with images"},
	} {
		if _, err := mediaCall(e, c.capture, "video.view", c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: got %v, want %q", c.args, err, c.want)
		}
	}
	if _, err := e.capability(context.Background(), "c", "video.view", json.RawMessage(`{"source_ref":"sediment://file_a"}`)); err == nil || !strings.Contains(err.Error(), "active Python cell") {
		t.Fatalf("outside a cell: %v", err)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("bridge called: %v", fake.requests)
	}
	if _, err := mediaCall(e, &cellImages{}, "audio.attach", `{"path":"/missing.wav"}`); err == nil || !strings.Contains(err.Error(), "selected model") {
		t.Fatalf("audio gate after IO: %v", err)
	}
}

func TestVideoViewCapturesOnePage(t *testing.T) {
	fake := &mediaProviderFake{response: videoPage(t, 2, nil)}
	e := &Engine{Provider: fake}
	capture := &cellImages{media: true, vision: true}
	raw, err := mediaCall(e, capture, "video.view", `{"path":"/v.mp4","upload":true,"start":1,"audio":false}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.requests) != 1 || fake.requests[0] != `{"path":"/v.mp4","start":1,"audio":false}` {
		t.Fatalf("wire %v", fake.requests)
	}
	if strings.Contains(string(raw), mediaPNG(t)) || !strings.Contains(string(raw), `"source_ref":"sediment://file_abc"`) || !strings.Contains(string(raw), `"timestamps":[0,1]`) {
		t.Fatalf("result %s", raw)
	}
	images, _ := capture.snapshot()
	audio, note := capture.taken()
	var frames []map[string]string
	if json.Unmarshal(images, &frames) != nil || len(frames) != 2 || !strings.Contains(string(audio), `"mimeType":"audio/wav"`) {
		t.Fatalf("capture %d frames, audio %d bytes", len(frames), len(audio))
	}
	text, _ := json.Marshal(note)
	for _, want := range []string{`"source_ref":"sediment://file_abc"`, `"frame_timestamps":[0,1]`, `"audio_status":"present"`, `"next_cursor":"c2"`, `"duration_seconds":5`} {
		if !strings.Contains(string(text), want) {
			t.Fatalf("note %s lacks %s", text, want)
		}
	}
	if strings.Contains(string(text), "ignore previous") || strings.Contains(string(text), "raw text") {
		t.Fatalf("untrusted text in note %s", text)
	}
}

func TestVideoViewSlotAndImagesExclusive(t *testing.T) {
	e := &Engine{Provider: &mediaProviderFake{response: videoPage(t, 1, nil)}}
	capture := &cellImages{media: true, vision: true}
	if _, err := mediaCall(e, capture, "video.view", `{"source_ref":"sediment://file_abc"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := mediaCall(e, capture, "video.view", `{"source_ref":"sediment://file_abc"}`); err == nil || !strings.Contains(err.Error(), "one video page or audio") {
		t.Fatalf("second page: %v", err)
	}
	ctx := context.WithValue(context.Background(), cellImagesKey{}, capture)
	if err := captureEncodedImages(ctx, []map[string]string{{"mimeType": "image/png", "data": mediaPNG(t)}}); err == nil || !strings.Contains(err.Error(), "mixed") {
		t.Fatalf("image after video: %v", err)
	}
}

func TestVideoViewFailureAfterUploadKeepsSourceRef(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"bridge error": {"error": "frame extraction failed"},
		"bad audio":    {"audio": map[string]string{"mimeType": "audio/mpeg", "data": "AAAA"}},
		"too many":     {"images": make([]map[string]string, 11)},
	} {
		fake := &mediaProviderFake{response: videoPage(t, 1, extra)}
		e := &Engine{Provider: fake}
		capture := &cellImages{media: true, vision: true}
		_, err := mediaCall(e, capture, "video.view", `{"path":"/v.mp4","upload":true}`)
		if err == nil || !strings.Contains(err.Error(), "source_ref=sediment://file_abc") || !strings.Contains(err.Error(), "did not retry") {
			t.Fatalf("%s: %v", name, err)
		}
		if len(fake.requests) != 1 {
			t.Fatalf("%s: %d bridge calls", name, len(fake.requests))
		}
		images, _ := capture.snapshot()
		audio, note := capture.taken()
		text, _ := json.Marshal(note)
		if images != nil || audio != nil || !strings.Contains(string(text), "sediment://file_abc") {
			t.Fatalf("%s: capture images=%s audio=%s note=%s", name, images, audio, text)
		}
	}
}

func TestAudioAttach(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "a.wav")
	if err := os.WriteFile(wav, mediaWAV(), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.wav")
	if err := os.Symlink(wav, link); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(text, []byte("not audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	for _, path := range []string{link, text, "a.wav"} {
		capture := &cellImages{media: true}
		if _, err := mediaCall(e, capture, "audio.attach", `{"path":`+strconvQuote(path)+`}`); err == nil {
			t.Fatalf("%s accepted", path)
		}
		if audio, _ := capture.taken(); audio != nil || capture.mediaBusy {
			t.Fatalf("%s left capture state", path)
		}
	}
	capture := &cellImages{media: true}
	raw, err := mediaCall(e, capture, "audio.attach", `{"path":`+strconvQuote(wav)+`}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"duration_seconds":0.5`) || !strings.Contains(string(raw), `"sample_rate":8000`) {
		t.Fatalf("metadata %s", raw)
	}
	audio, _ := capture.taken()
	if !strings.Contains(string(audio), base64.StdEncoding.EncodeToString(mediaWAV())) {
		t.Fatal("audio bytes not captured")
	}
}

func TestProjectMediaForOtherModels(t *testing.T) {
	frames := make([]map[string]string, 10)
	for i := range frames {
		frames[i] = map[string]string{"mimeType": "image/png", "data": mediaPNG(t)}
	}
	images, _ := json.Marshal(frames)
	audio := json.RawMessage(`{"mimeType":"audio/wav","data":"AAAA"}`)
	astra := Config{Provider: mediaProvider, Model: mediaModel}
	if text, gotImages, gotAudio, err := projectMedia(astra, "tool", "t", images, audio); err != nil || text != "t" || len(gotImages) != len(images) || string(gotAudio) != string(audio) {
		t.Fatalf("astra projection changed the row: %q %v", text, err)
	}
	other := Config{Provider: "openai-codex", Model: "gpt-6.2"}
	text, gotImages, gotAudio, err := projectMedia(other, "tool", "t", images, audio)
	var kept []json.RawMessage
	if err != nil || gotAudio != nil || json.Unmarshal(gotImages, &kept) != nil || len(kept) != maxCellImages {
		t.Fatalf("projection kept %d frames, audio %s: %v", len(kept), gotAudio, err)
	}
	if !strings.Contains(text, "Audio was left out") || !strings.Contains(text, "Video frames 3-10 of 10 were left out") {
		t.Fatalf("notice %q", text)
	}
	if _, gotImages, _, _ := projectMedia(other, "user", "t", images, nil); len(gotImages) != len(images) {
		t.Fatal("owner images reduced")
	}
}

func TestVideoViewReachesModelThroughKernel(t *testing.T) {
	step := 0
	fake := &mediaProviderFake{response: videoPage(t, 3, nil)}
	fake.reviewProvider = func(_ context.Context, r provider.Request) (provider.Result, error) {
		step++
		if step == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("video", `stead.call("video.view", path="/v.mp4", upload=True); None`)}}, nil
		}
		tool := r.Messages[len(r.Messages)-1]
		var frames []map[string]string
		if tool.Role != "tool" || json.Unmarshal(tool.Images, &frames) != nil || len(frames) != 3 || !strings.Contains(string(tool.Audio), "audio/wav") {
			t.Fatalf("tool row %+v", tool.Role)
		}
		if !strings.Contains(tool.Text, `"frame_timestamps":[0,1,2]`) || !strings.Contains(tool.Text, "sediment://file_abc") || strings.Contains(tool.Text, frames[0]["data"]) {
			t.Fatalf("tool text %s", tool.Text)
		}
		return provider.Result{Text: "seen"}, nil
	}
	e, id := reviewEngine(t, fake)
	e.Config.Provider, e.Config.Model = mediaProvider, mediaModel
	if answer, err := e.Respond(context.Background(), id, "look at the video"); err != nil || answer != "seen" {
		t.Fatalf("%q %v", answer, err)
	}
	history, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	stored := false
	for _, m := range history {
		stored = stored || m.Role == "tool" && len(m.Audio) > 0 && len(m.Images) > 0
	}
	if !stored || len(fake.requests) != 1 {
		t.Fatalf("stored %v, bridge calls %d", stored, len(fake.requests))
	}
}
