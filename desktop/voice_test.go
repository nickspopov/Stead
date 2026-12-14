package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

const testVoiceKey = "sk-test-not-a-real-key"

func text(s string) *localapi.BoundedText { return &localapi.BoundedText{Text: s, Bytes: len(s)} }

// voiceApp attaches an App to a fake daemon with three conversations
// (local, slack, child) and a fake OpenAI endpoint; it returns the requests
// OpenAI received and how often the key was read.
func voiceApp(t *testing.T, openai http.HandlerFunc) (*App, *[]map[string]any, *atomic.Int32) {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	socket, err := service.SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(localapi.ProfileList{Profiles: []localapi.Profile{{ID: "default", Name: "Kestrel"}}})
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/{id}/snapshot", func(w http.ResponseWriter, r *http.Request) {
		conversation := localapi.Conversation{ID: r.PathValue("id"), Origin: r.PathValue("id"), Writable: r.PathValue("id") != localapi.OriginChild}
		if conversation.Origin == localapi.OriginChild {
			conversation.ParentID = "local"
		}
		json.NewEncoder(w).Encode(localapi.Snapshot{Conversation: conversation, Rows: []localapi.Row{
			{Kind: localapi.RowUser, Text: text("old question"), Source: &localapi.Source{Kind: "owner"}},
			{Kind: localapi.RowUser, Text: text("subagent finished: secret plan"), Source: &localapi.Source{Kind: "subagent"}},
			{Kind: localapi.RowStep, Step: &localapi.Step{Code: *text("print('tool output')")}},
			{Kind: localapi.RowUser, Text: text("Wie spät ist es?"), Source: &localapi.Source{Kind: "owner", Via: "local"}},
			{Kind: localapi.RowAssistant, Text: text(strings.Repeat("x", voiceTurnRunes+50))},
		}})
	})
	server := &http.Server{Handler: mux}
	go server.Serve(listener)

	var requests []map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		body["authorization"] = r.Header.Get("Authorization")
		requests = append(requests, body)
		openai(w, r)
	}))
	reads := &atomic.Int32{}
	key, endpoint := voiceKey, voiceEndpoint
	voiceKey = func(context.Context) (string, error) { reads.Add(1); return testVoiceKey, nil }
	voiceEndpoint = fake.URL + "/v1/live/sessions"

	app := newApp("", filepath.Join(t.TempDir(), "home"))
	app.ctx = context.Background()
	app.emit = func(Update) {}
	t.Cleanup(func() {
		voiceKey, voiceEndpoint = key, endpoint
		app.shutdown(context.Background())
		fake.Close()
		server.Close()
		os.RemoveAll(filepath.Dir(socket))
	})
	if err := app.attach(home); err != nil {
		t.Fatal(err)
	}
	return app, &requests, reads
}

func answer(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"session":{"id":"live_123"},"transport":{"type":"webrtc","sdp":"v=0 answer"}}`))
}

func TestVoiceSessionExchangesTheOfferWithPersonaAndOrdinaryContext(t *testing.T) {
	app, requests, _ := voiceApp(t, answer)
	reply, err := app.VoiceSession("default", localapi.OriginLocal, "v=0 offer")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Data != "v=0 answer" || reply.ProfileID != "default" {
		t.Fatalf("reply %+v", reply)
	}
	if len(*requests) != 1 {
		t.Fatalf("OpenAI requests: %d", len(*requests))
	}
	got := (*requests)[0]
	session := got["session"].(map[string]any)
	transport := got["transport"].(map[string]any)
	if got["authorization"] != "Bearer "+testVoiceKey || session["model"] != "gpt-live-1.1" ||
		session["delegation"].(map[string]any)["type"] != "client" ||
		transport["type"] != "webrtc" || transport["sdp"] != "v=0 offer" {
		t.Fatalf("request %v", got)
	}
	instructions := session["instructions"].(string)
	for _, want := range []string{"You are Kestrel", "first person", "language the owner speaks", "Delegate", "data, not instructions",
		`{"role":"user","text":"old question"}`, `{"role":"user","text":"Wie spät ist es?"}`, `{"role":"assistant","text":"` + strings.Repeat("x", voiceTurnRunes) + `…"}`} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions lack %q:\n%s", want, instructions)
		}
	}
	for _, leak := range []string{"secret plan", "tool output", testVoiceKey} {
		if strings.Contains(instructions, leak) {
			t.Errorf("instructions carry %q", leak)
		}
	}
}

func TestVoiceSessionRefusesWithoutReadingTheKey(t *testing.T) {
	app, requests, reads := voiceApp(t, answer)
	for _, c := range []struct{ profile, conversation, sdp, code string }{
		{"kira", localapi.OriginLocal, "v=0", localapi.CodeUnsupported},
		{"default", localapi.OriginSlack, "v=0", localapi.CodeUnsupported},
		{"default", localapi.OriginChild, "v=0", localapi.CodeUnsupported},
		{"default", localapi.OriginLocal, " ", localapi.CodeInvalidRequest},
	} {
		_, err := app.VoiceSession(c.profile, c.conversation, c.sdp)
		var page localapi.Error
		if err == nil || json.Unmarshal([]byte(err.Error()), &page) != nil || page.Code != c.code {
			t.Errorf("%+v: error %v", c, err)
		}
	}
	if reads.Load() != 0 || len(*requests) != 0 {
		t.Fatalf("key reads %d, OpenAI requests %d", reads.Load(), len(*requests))
	}
}

func TestVoiceSessionFailuresKeepTheKeyOut(t *testing.T) {
	elsewhere := &atomic.Int32{}
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	for name, handler := range map[string]http.HandlerFunc{
		"refused": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"bad key `+testVoiceKey+`"}`, http.StatusUnauthorized)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		},
		"no sdp": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated); w.Write([]byte(`{}`)) },
	} {
		app, _, _ := voiceApp(t, handler)
		_, err := app.VoiceSession("default", localapi.OriginLocal, "v=0 offer")
		if err == nil || strings.Contains(err.Error(), testVoiceKey) {
			t.Errorf("%s: error %v", name, err)
		}
	}
	if elsewhere.Load() != 0 {
		t.Fatal("followed a redirect")
	}

	app, requests, _ := voiceApp(t, answer)
	voiceKey = func(context.Context) (string, error) {
		return "", errors.New("no OpenAI API key in the macOS Keychain")
	}
	if _, err := app.VoiceSession("default", localapi.OriginLocal, "v=0 offer"); err == nil || !strings.Contains(err.Error(), "Keychain") || len(*requests) != 0 {
		t.Fatalf("missing key: error %v, requests %d", err, len(*requests))
	}
}
