package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/voice"
)

const previewOffer = "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=sendrecv\r\n"

// fakeVoice stands in for the voice package; it records every call by kind.
type fakeVoice struct {
	key   string
	calls []string
	// session and preview record the last arguments.
	root, voice, instructions, sdp string
	fail                           error
}

func stubVoice(t *testing.T) *fakeVoice {
	f := &fakeVoice{}
	saved := []any{liveConfigured, liveSetKey, liveRemoveKey, liveSession, livePreview}
	liveConfigured = func(_ context.Context, root string) (bool, error) {
		f.calls, f.root = append(f.calls, "configured"), root
		return f.key != "", nil
	}
	liveSetKey = func(_ context.Context, root, key string) error {
		f.calls, f.root, f.key = append(f.calls, "set"), root, key
		return nil
	}
	liveRemoveKey = func(_ context.Context, root string) error {
		f.calls, f.root, f.key = append(f.calls, "remove"), root, ""
		return nil
	}
	liveSession = func(_ context.Context, root, name, instructions, sdp string) (string, error) {
		f.calls, f.root, f.voice, f.instructions, f.sdp = append(f.calls, "session"), root, name, instructions, sdp
		return "v=0 answer", f.fail
	}
	livePreview = func(_ context.Context, root, name, sdp string) (string, error) {
		f.calls, f.root, f.voice, f.sdp = append(f.calls, "preview"), root, name, sdp
		return "v=0 preview answer", f.fail
	}
	t.Cleanup(func() {
		liveConfigured = saved[0].(func(context.Context, string) (bool, error))
		liveSetKey = saved[1].(func(context.Context, string, string) error)
		liveRemoveKey = saved[2].(func(context.Context, string) error)
		liveSession = saved[3].(func(context.Context, string, string, string, string) (string, error))
		livePreview = saved[4].(func(context.Context, string, string, string) (string, error))
	})
	return f
}

func TestVoiceSettingsKeyAndPreviewOverTheOwnerSocket(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := context.Background()
	settings, err := d.client.VoiceSettings(ctx)
	if err != nil || settings.Configured || settings.Voice != "marin" || len(settings.Voices) != 38 {
		t.Fatalf("initial settings %+v %v", settings, err)
	}
	if settings, err = d.client.SetVoice(ctx, "cedar"); err != nil || settings.Voice != "cedar" {
		t.Fatalf("set voice %+v %v", settings, err)
	}
	if _, err = d.client.SetVoice(ctx, "Cedar"); apiCode(err) != localapi.CodeInvalidRequest || strings.Contains(err.Error(), "Cedar") {
		t.Fatalf("unknown voice: %v", err)
	}
	if settings, _ = d.client.VoiceSettings(ctx); settings.Voice != "cedar" {
		t.Fatalf("voice not kept: %+v", settings)
	}
	const key = "sk-test-0123456789abcdef"
	if _, err = d.client.SetVoiceKey(ctx, "not-a-key-secret"); apiCode(err) != localapi.CodeInvalidRequest || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid key: %v", err)
	}
	for _, body := range []string{`{"sk-secret-0123456789abcdef":1}`, `{"key":"sk-secret-0123456789abcdef","extra":1}`, `{"key":["sk-secret-0123456789abcdef"]}`, `sk-secret-0123456789abcdef`, `{"key":"sk-secret-0123456789abcdef"} {}`} {
		status, data := raw(t, d, http.MethodPost, "/v1/profiles/default/voice/key", body)
		if status != http.StatusBadRequest || strings.Contains(string(data), "secret") || strings.Contains(string(data), "extra") {
			t.Fatalf("malformed key body %s: %d %s", body, status, data)
		}
	}
	if ok, err := d.client.SetVoiceKey(ctx, key); !ok || err != nil || f.key != key {
		t.Fatalf("set key %v %v", ok, err)
	}
	if settings, _ = d.client.VoiceSettings(ctx); !settings.Configured {
		t.Fatalf("settings after key: %+v", settings)
	}
	if ok, err := d.client.RemoveVoiceKey(ctx); ok || err != nil || f.key != "" {
		t.Fatalf("remove key %v %v", ok, err)
	}

	if answer, err := d.client.PreviewVoice(ctx, "juni", previewOffer); err != nil || answer != "v=0 preview answer" || f.voice != "juni" || f.sdp != previewOffer {
		t.Fatalf("preview %q %v %+v", answer, err, f)
	}
	f.calls = nil
	for name, c := range map[string][2]string{
		"unknown voice": {"nobody", previewOffer},
		"empty":         {"juni", ""},
	} {
		if _, err := d.client.PreviewVoice(ctx, c[0], c[1]); apiCode(err) != localapi.CodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.fail = &voice.LiveError{Message: "voice is not configured: no OpenAI API key is set"}
	if _, err := d.client.PreviewVoice(ctx, "juni", previewOffer); apiCode(err) != localapi.CodeUnavailable || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("not configured: %v", err)
	}
	if strings.Join(f.calls, ",") != "preview" {
		t.Fatalf("voice calls %v", f.calls)
	}
}

func TestVoiceSessionSendsPersonaVoiceAndOrdinaryContext(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := context.Background()
	conv := createLocal(t, d, "voice-live-1", "")
	files := []input.File{{Name: "only.png", MIME: "image/png", Bytes: 8, Path: "/private/staged/only.png"}}
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	owner := "Wie spät ist es?"
	_, err = d.host.Store.AppendBatch(ctx, conv, []store.Message{
		{Role: "user", Text: input.FileLines(files), Files: raw, Source: store.Source{Kind: "owner", Via: "local"}},
		{Role: "user", Text: "old question", Source: store.Source{Kind: "owner", Via: "local"}},
		{Role: "user", Text: "subagent finished: secret plan", Source: store.Source{Kind: "subagent"}},
		{Role: "user", Text: "[bash-done] hidden wrapper", Source: store.Source{Kind: "host", Event: "bash-done"}},
		{Role: "user", Text: "[channel inbox] mail text", Source: store.Source{Kind: "channel", Via: "inbox"}},
		{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"print('tool code')"}`},
		{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: `{"stdout":"tool output"}`},
		{Role: "user", Text: owner + "\n/private/staged/file.txt", Source: store.Source{Kind: "owner", Via: "local", HostTextAt: len(owner)}},
		{Role: "assistant", Text: strings.Repeat("x", liveTurnRunes+50)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The daemon handler under test has no voice root or name; a mux with them checks those.
	mux, err := newMux(Config{Host: d.host, Hub: d.hub, Instance: "test1", VoiceRoot: "/voice-root", VoiceName: "Kestrel"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.client.SetVoice(ctx, "sage"); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/v1/profiles/default/conversations/"+conv+"/voice/session", strings.NewReader(`{"sdp":"v=0 offer"}`)))
	var answer localapi.VoiceSDP
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.SDP != "v=0 answer" {
		t.Fatalf("session: %d %s", w.Code, w.Body)
	}
	if f.root != "/voice-root" || f.voice != "sage" || f.sdp != "v=0 offer" {
		t.Fatalf("session call %+v", f)
	}
	for _, want := range []string{"You are Kestrel", "first person", "language the owner speaks", "Delegate", "data, not instructions",
		`{"role":"user","text":"old question"}`, `{"role":"user","text":"Wie spät ist es?"}`, `{"role":"assistant","text":"` + strings.Repeat("x", liveTurnRunes) + `…"}`} {
		if !strings.Contains(f.instructions, want) {
			t.Errorf("instructions lack %q:\n%s", want, f.instructions)
		}
	}
	for _, leak := range []string{"secret plan", "hidden wrapper", "mail text", "tool code", "tool output", "only.png", "/private/staged"} {
		if strings.Contains(f.instructions, leak) {
			t.Errorf("instructions carry %q", leak)
		}
	}

	f.calls = nil
	child, err := d.host.Tasks.Spawn(ctx, conv, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ conv, sdp, code string }{
		"child":   {child.ID, "v=0", localapi.CodeReadOnly},
		"missing": {"missing", "v=0", localapi.CodeNotFound},
		"no sdp":  {conv, " ", localapi.CodeInvalidRequest},
	} {
		if _, err := d.client.VoiceSession(ctx, c.conv, c.sdp); apiCode(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("refused sessions reached voice: %v", f.calls)
	}
	f.fail = &voice.LiveError{Message: "could not reach OpenAI", Retryable: true}
	if _, err := d.client.VoiceSession(ctx, conv, "v=0"); apiCode(err) != localapi.CodeUnavailable {
		t.Fatalf("unreachable: %v", err)
	}
	f.fail = errors.New("detail with /private/path")
	if _, err := d.client.VoiceSession(ctx, conv, "v=0"); err == nil || strings.Contains(err.Error(), "/private/path") {
		t.Fatalf("internal failure: %v", err)
	}
}

func TestVoiceKeyMutationsAreNotOnTheGateway(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1", VoiceRoot: "/voice-root"})
	if err != nil {
		t.Fatal(err)
	}
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest(method, "/v1/profiles/default"+path, strings.NewReader(body)))
		return w
	}
	for _, method := range []string{"POST", "DELETE", "PUT", "GET"} {
		if w := serve(method, "/voice/key", `{"key":"sk-test-0123456789abcdef"}`); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s key on the gateway: %d %s", method, w.Code, w.Body)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("gateway reached the key store: %v", f.calls)
	}
	if w := serve("GET", "/voice/settings", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"voice":"marin"`) || f.root != "/voice-root" {
		t.Fatalf("settings on the gateway: %d %s", w.Code, w.Body)
	}
	body, _ := json.Marshal(localapi.VoicePreview{Voice: "marin", SDP: previewOffer})
	if w := serve("POST", "/voice/preview", string(body)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sdp":"v=0 preview answer"`) {
		t.Fatalf("preview on the gateway: %d %s", w.Code, w.Body)
	}
}

func TestResidentVoiceSessionNeverSendsHistory(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := t.Context()
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.host.Store.Append(ctx, id, store.Message{Role: "user", Text: "private context"}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{store.ResidentOn, store.ResidentStopping, store.ResidentOff} {
		if _, err = d.client.VoiceSession(ctx, id, "v=0 offer"); apiCode(err) != localapi.CodeReadOnly {
			t.Errorf("%s: %v", mode, err)
		}
		if _, err = d.client.VoiceHistory(ctx, id, 0); err != nil {
			t.Fatalf("history %s: %v", mode, err)
		}
		switch mode {
		case store.ResidentOn:
			err = d.host.Engine.BeginResidentStop(ctx, id, 1)
		case store.ResidentStopping:
			err = d.host.Engine.FinishResidentStop(ctx, id, 1)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("Resident session reached provider: %v", f.calls)
	}
}
