package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

func TestVoiceBindingsForwardToTheDaemon(t *testing.T) {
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
	var appended localapi.VoiceAppend
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /v1/profiles/default/conversations/c1/voice", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&appended)
		json.NewEncoder(w).Encode(localapi.VoiceAppended{Appended: true})
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/c1/voice", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(localapi.VoicePage{Calls: []localapi.VoiceCall{
			{ID: "rtc_2", StartedAt: "2026-01-02T03:04:05Z", Frames: []localapi.VoiceFrame{{Speaker: "delegation", StartMS: 5, EndMS: 5, RequestID: r.URL.Query().Get("before")}}},
			{ID: "rtc_1", StartedAt: "2026-01-01T03:04:05Z", Text: "Owner: hi"},
		}})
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

	frames := []localapi.VoiceFrame{{Speaker: "owner", StartMS: 0, EndMS: 800, Text: "hi"}}
	ok, err := app.AppendVoice("default", "c1", "rtc_1", 2, frames, 4)
	if err != nil || !ok.Data || !reflect.DeepEqual(appended, localapi.VoiceAppend{CallID: "rtc_1", Seq: 2, Frames: frames, Epoch: 4}) {
		t.Fatalf("append %+v %v, daemon got %+v", ok, err, appended)
	}
	page, err := app.VoiceHistory("default", "c1", 42)
	data, _ := json.Marshal(page.Data)
	if err != nil || string(data) != `{"calls":[{"id":"rtc_2","started_at":"2026-01-02T03:04:05Z","frames":[{"speaker":"delegation","start_ms":5,"end_ms":5,"request_id":"42"}]},{"id":"rtc_1","started_at":"2026-01-01T03:04:05Z","text":"Owner: hi"}],"next":0}` {
		t.Fatalf("history %s %v", data, err)
	}
}
