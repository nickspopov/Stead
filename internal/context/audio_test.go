package context

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// wavFixture is 16 kHz mono 16-bit PCM (32000 bytes per second) with dataBytes
// of silence; declared overrides the data chunk size when nonzero.
func wavFixture(dataBytes int, declared uint32) []byte {
	if declared == 0 {
		declared = uint32(dataBytes)
	}
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+dataBytes))
	b.WriteString("WAVEfmt ")
	for _, field := range []any{uint32(16), uint16(1), uint16(1), uint32(16000), uint32(32000), uint16(2), uint16(16)} {
		binary.Write(&b, binary.LittleEndian, field)
	}
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, declared)
	b.Write(make([]byte, dataBytes))
	return b.Bytes()
}

func audioField(wav []byte) json.RawMessage {
	encoded, _ := json.Marshal(map[string]string{"mimeType": "audio/wav", "data": base64.StdEncoding.EncodeToString(wav)})
	return encoded
}

func TestHistoryAudioDurationRoundsUpAndBoundsStreamedData(t *testing.T) {
	for _, c := range []struct {
		wav     []byte
		seconds int
	}{{wavFixture(96000, 0), 3}, {wavFixture(96002, 0), 4}, {wavFixture(32000, 0xFFFFFFFF), 1}} {
		data, seconds, err := historyAudio(audioField(c.wav))
		if err != nil || seconds != c.seconds || !bytes.Equal(data, c.wav) {
			t.Fatalf("duration = %d, %v; want %d", seconds, err, c.seconds)
		}
	}
	for _, raw := range []string{`not-json`, `{"mimeType":"audio/mpeg","data":"AAAA"}`, `{"mimeType":"audio/wav","data":"not base64"}`, `{"mimeType":"audio/wav","data":"AAAAAAAAAAAAAAAA"}`} {
		state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Audio: json.RawMessage(raw)}}}
		m, _ := manager(t, state, nil, Config{})
		if _, err := m.Inspect(context.Background(), "a", "base"); err == nil {
			t.Fatalf("invalid audio accepted: %s", raw)
		}
	}
}

func TestAudioIsEstimatedByDurationAndNeverReachesSummary(t *testing.T) {
	audio := audioField(wavFixture(30*32000, 0))
	payload := base64.StdEncoding.EncodeToString(wavFixture(30*32000, 0))
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: "listen to this clip"},
		{ID: 2, Role: "assistant", ToolCallID: "v", ToolName: "python_repl", Arguments: `{"code":"view()"}`},
		{ID: 3, Role: "tool", ToolCallID: "v", Text: "audio attached", Audio: audio},
	}}
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if strings.Contains(prompt, payload[:100]) || strings.Contains(prompt, `"data":`) || !strings.Contains(prompt, "[audio omitted; do not infer its content]") {
			t.Fatalf("summary source leaked audio or hid its omission: %d bytes", len(prompt))
		}
		return "A clip's audio was attached; its content is unavailable in this summary.", nil
	}, Config{ContextTokens: 1000000, TailTokens: 120})
	ctx := context.Background()
	built, err := m.Build(ctx, "a", "base")
	if err != nil || calls != 0 || built.Manifest.Budget.ImageBytes != 44+30*32000 || built.Manifest.Budget.EstimatedInputTokens > 5000 || built.Manifest.Budget.EstimatedInputTokens < 30*audioTokensPerSecond {
		t.Fatalf("audio accounting: %#v %v", built.Manifest.Budget, err)
	}
	if !bytes.Equal(built.History[2].Audio, audio) {
		t.Fatal("assembly changed native audio")
	}
	state.messages = append(state.messages, store.Message{ID: 4, Role: "user", Text: "recent"}, store.Message{ID: 5, Role: "assistant", Text: "tail"})
	compacted, err := m.Compact(ctx, "a", "base")
	if err != nil || calls != 1 || compacted.Manifest.SummaryThrough != 3 || len(compacted.History) != 2 || compacted.Manifest.Budget.ImageBytes != 0 {
		t.Fatalf("audio compaction: %#v calls=%d err=%v", compacted.Manifest, calls, err)
	}
	if !bytes.Equal(state.messages[2].Audio, audio) {
		t.Fatal("compaction changed source audio")
	}
}

func TestAudioCountsTowardMediaBytePressure(t *testing.T) {
	images := imageBudgetFixture(4 << 20)
	frames := imageBudgetFixture(2 << 20)
	audio := audioField(wavFixture(5<<20, 0))
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: "old image", Images: images},
		{ID: 2, Role: "assistant", Text: "latest clip"},
		{ID: 3, Role: "assistant", ToolCallID: "v", ToolName: "python_repl", Arguments: `{"code":"view()"}`},
		{ID: 4, Role: "tool", ToolCallID: "v", Text: "frames and audio", Images: frames, Audio: audio},
	}}
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		calls++
		return "An earlier image was attached; visual content omitted.", nil
	}, Config{ContextTokens: 10000000, TailTokens: 1})
	ctx := context.Background()
	built, err := m.Build(ctx, "a", "base")
	if err != nil || calls != 1 || built.Manifest.SummaryThrough != 1 || built.Manifest.Budget.ImageBytes != 2<<20+44+5<<20 {
		t.Fatalf("media pressure did not compact the image prefix: %#v calls=%d err=%v", built.Manifest, calls, err)
	}
	if len(built.History) != 3 || !bytes.Equal(built.History[2].Audio, audio) || !bytes.Equal(built.History[2].Images, frames) {
		t.Fatal("latest media group changed")
	}

	state = &fakeState{messages: []store.Message{
		{ID: 1, Role: "assistant", ToolCallID: "v", ToolName: "python_repl", Arguments: `{"code":"view()"}`},
		{ID: 2, Role: "tool", ToolCallID: "v", Images: images, Audio: audioField(wavFixture(7<<20, 0))},
	}}
	m, _ = manager(t, state, func(context.Context, string) (string, error) {
		calls++
		return "", nil
	}, Config{ContextTokens: 10000000})
	if _, err := m.Build(ctx, "a", "base"); !errors.Is(err, ErrBudget) || !strings.Contains(err.Error(), "decoded image and audio bytes") || calls != 1 {
		t.Fatalf("latest group over the media limit: %v calls=%d", err, calls)
	}
}
