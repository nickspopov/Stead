package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

// TestLiveVoiceBindingsForwardToTheDaemon checks that each voice binding is a
// plain request to the daemon and unwraps the JSON answer.
func TestLiveVoiceBindingsForwardToTheDaemon(t *testing.T) {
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
	var requests []string
	settings := localapi.VoiceSettings{Configured: true, Voice: "cedar", Voices: []string{"cedar", "marin"}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles/kira/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/v1/profiles/kira")+" "+string(body))
		switch r.URL.Path {
		case "/v1/profiles/kira/voice/settings":
			json.NewEncoder(w).Encode(settings)
		case "/v1/profiles/kira/voice/key":
			json.NewEncoder(w).Encode(localapi.VoiceKeyState{Configured: r.Method == http.MethodPost})
		case "/v1/profiles/kira/voice/preview":
			json.NewEncoder(w).Encode(localapi.VoiceSDP{SDP: "v=0 preview answer"})
		case "/v1/profiles/kira/conversations/c1/voice/session":
			json.NewEncoder(w).Encode(localapi.VoiceSDP{SDP: "v=0 answer"})
		case "/v1/profiles/kira/conversations/c1/voice/preview":
			json.NewEncoder(w).Encode(localapi.ResidentVoicePreview{Input: []localapi.VoiceTurn{{Role: "user", Text: "hi"}}, Messages: 1, Bytes: 2})
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(localapi.Error{Code: localapi.CodeUnavailable, Message: "voice is not configured"})
		}
	})
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Close()
		os.RemoveAll(filepath.Dir(socket))
	})
	app := newApp("", filepath.Join(t.TempDir(), "home"))
	app.ctx = context.Background()
	app.emit = func(Update) {}
	t.Cleanup(func() { app.shutdown(context.Background()) })
	if err = app.attach(home); err != nil {
		t.Fatal(err)
	}

	if got, err := app.VoiceSettings("kira"); err != nil || got.Data.Voice != "cedar" || !got.Data.Configured || got.ProfileID != "kira" {
		t.Fatalf("settings %+v %v", got, err)
	}
	if got, err := app.SetVoice("kira", "cedar"); err != nil || got.Data.Voice != "cedar" {
		t.Fatalf("set voice %+v %v", got, err)
	}
	if got, err := app.SetVoiceKey("kira", "sk-test-0123456789abcdef"); err != nil || !got.Data {
		t.Fatalf("set key %+v %v", got, err)
	}
	if got, err := app.RemoveVoiceKey("kira"); err != nil || got.Data {
		t.Fatalf("remove key %+v %v", got, err)
	}
	if got, err := app.VoiceSession("kira", "c1", "v=0 offer", 3); err != nil || got.Data != "v=0 answer" {
		t.Fatalf("session %+v %v", got, err)
	}
	if got, err := app.ResidentVoicePreview("kira", "c1"); err != nil || got.Data.Messages != 1 || got.Data.Input[0].Text != "hi" {
		t.Fatalf("voice preview %+v %v", got, err)
	}
	if got, err := app.PreviewVoice("kira", "juni", "v=0 sendrecv"); err != nil || got.Data != "v=0 preview answer" {
		t.Fatalf("preview %+v %v", got, err)
	}
	_, err = app.VoiceSession("kira", "c2", "v=0 offer", 0)
	var page localapi.Error
	if err == nil || json.Unmarshal([]byte(err.Error()), &page) != nil || page.Code != localapi.CodeUnavailable {
		t.Fatalf("daemon error: %v", err)
	}
	want := []string{
		"GET /voice/settings ",
		`POST /voice/settings {"voice":"cedar"}`,
		`POST /voice/key {"key":"sk-test-0123456789abcdef"}`,
		"DELETE /voice/key ",
		`POST /conversations/c1/voice/session {"sdp":"v=0 offer","epoch":3}`,
		"GET /conversations/c1/voice/preview ",
		`POST /voice/preview {"voice":"juni","sdp":"v=0 sendrecv"}`,
		`POST /conversations/c2/voice/session {"sdp":"v=0 offer"}`,
	}
	if strings.Join(requests, "\n") != strings.Join(want, "\n") {
		t.Fatalf("daemon requests:\n%s", strings.Join(requests, "\n"))
	}
}
