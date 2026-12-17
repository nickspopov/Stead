package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

func TestResidentBindingsForwardToTheDaemon(t *testing.T) {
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
	exists := false
	var command localapi.Command
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /v1/profiles/default/resident", func(w http.ResponseWriter, r *http.Request) {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(localapi.Error{Code: localapi.CodeNotFound, Message: "no Resident", Details: map[string]string{"reason": localapi.ReasonNoResident}})
			return
		}
		json.NewEncoder(w).Encode(localapi.Resident{ID: "r1", Mode: "off", Epoch: 2})
	})
	var chatQuery string
	mux.HandleFunc("GET /v1/profiles/default/conversations/r1/chat", func(w http.ResponseWriter, r *http.Request) {
		chatQuery = r.URL.RawQuery
		json.NewEncoder(w).Encode(localapi.ChatPage{ConversationID: "r1", Items: []localapi.ChatItem{}})
	})
	mux.HandleFunc("POST /v1/profiles/default/commands", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&command)
		json.NewEncoder(w).Encode(localapi.Receipt{RequestID: command.RequestID, Status: "accepted"})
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

	none, err := app.Resident("default")
	if data, _ := json.Marshal(none.Data); err != nil || string(data) != "null" {
		t.Fatalf("Resident without one = %s, %v", data, err)
	}
	exists = true
	if got, err := app.Resident("default"); err != nil || *got.Data != (localapi.Resident{ID: "r1", Mode: "off", Epoch: 2}) {
		t.Fatalf("Resident = %+v, %v", got, err)
	}
	if _, err = app.SubmitResident("default", "q1", "r1", "hello", "follow_up", []string{"s1"}, 2, ""); err != nil {
		t.Fatal(err)
	}
	if command.Type != localapi.CommandInputSubmit || command.ConversationID != "r1" ||
		string(command.Payload) != `{"text":"hello","mode":"follow_up","attachment_ids":["s1"],"resident_epoch":2}` {
		t.Fatalf("SubmitResident sent %+v (%s)", command, command.Payload)
	}
	if _, err = app.SubmitResident("default", "q2", "r1", "turn left", "steer", nil, 2, "a:7"); err != nil {
		t.Fatal(err)
	}
	if string(command.Payload) != `{"text":"turn left","mode":"steer","resident_epoch":2,"reply_to":"a:7"}` {
		t.Fatalf("SubmitResident steer sent %s", command.Payload)
	}
	if _, err = app.SubmitVoice("default", "q3", "r1", "what's new", "earlier", 2); err != nil {
		t.Fatal(err)
	}
	if string(command.Payload) != `{"text":"what's new","mode":"follow_up","voice":{"context":"earlier"},"resident_epoch":2}` {
		t.Fatalf("SubmitVoice sent %s", command.Payload)
	}
	for replyTo, want := range map[string]string{"": `{"text":"plain","mode":"follow_up"}`, "m:12": `{"text":"plain","mode":"follow_up","reply_to":"m:12"}`} {
		if _, err = app.Submit("default", "q4"+replyTo, "c1", "plain", "follow_up", nil, replyTo); err != nil {
			t.Fatal(err)
		}
		if command.ConversationID != "c1" || string(command.Payload) != want {
			t.Fatalf("Submit reply %q sent %+v (%s)", replyTo, command, command.Payload)
		}
	}
	if _, err = app.ChatAround("default", "r1", "m:12", 40); err != nil || chatQuery != "around=m%3A12&limit=40" {
		t.Fatalf("ChatAround queried %q: %v", chatQuery, err)
	}
	if _, err = app.ChatAfter("default", "r1", "MTox", 40); err != nil || chatQuery != "after=MTox&limit=40" {
		t.Fatalf("ChatAfter queried %q: %v", chatQuery, err)
	}
}
