package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/service"
)

// fakeDaemon makes home attachable: config.json plus a private socket at the
// home's control path that serves an idle event stream, the profile list and
// the default profile's conversations.
func fakeDaemon(t *testing.T) string {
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
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(localapi.ProfileList{Profiles: []localapi.Profile{{ID: "default", Name: "Stead"}}})
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(localapi.ConversationList{Conversations: []localapi.Conversation{{ID: "c1", Title: "first"}}})
	})
	mux.HandleFunc("POST /v1/profiles/default/commands", func(w http.ResponseWriter, r *http.Request) {
		var command localapi.Command
		json.NewDecoder(r.Body).Decode(&command)
		json.NewEncoder(w).Encode(localapi.Receipt{RequestID: command.RequestID, Type: command.Type, ConversationID: command.ConversationID, Status: "settled", Detail: string(command.Payload)})
	})
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Close()
		os.RemoveAll(filepath.Dir(socket))
	})
	return home
}

type recorder struct {
	mu      sync.Mutex
	updates []Update
}

func (r *recorder) emit(u Update) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updates = append(r.updates, u)
}

func (r *recorder) events() []Update {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Update
	for _, u := range r.updates {
		if u.Event != nil {
			out = append(out, u)
		}
	}
	return out
}

func attachedApp(t *testing.T) (*App, *recorder, string) {
	t.Helper()
	home := fakeDaemon(t)
	rec := &recorder{}
	app := newApp("", filepath.Join(t.TempDir(), "home"))
	app.ctx = context.Background()
	app.emit = rec.emit
	t.Cleanup(func() { app.shutdown(context.Background()) })
	if err := app.attach(home); err != nil {
		t.Fatal(err)
	}
	return app, rec, home
}

func TestUpdateFromAnEarlierAttachIsDropped(t *testing.T) {
	app, rec, home := attachedApp(t)
	if got := app.Home().Generation; got != 1 {
		t.Fatalf("generation after first attach = %d", got)
	}
	if err := app.attach(home); err != nil {
		t.Fatal(err)
	}
	if got := app.Home().Generation; got != 2 {
		t.Fatalf("generation after second attach = %d", got)
	}

	event := &localapi.Event{Kind: localapi.EventRunStarted, ProfileID: localapi.DefaultProfile, ConversationID: "c1"}
	for _, generation := range []uint64{1, 2} {
		updates := make(chan localclient.Update, 1)
		updates <- localclient.Update{Event: event}
		close(updates)
		app.forward(generation, updates)
	}
	got := rec.events()
	if len(got) != 1 || got[0].Generation != 2 || got[0].ProfileID != localapi.DefaultProfile || got[0].Event.ConversationID != "c1" {
		t.Fatalf("emitted %+v, want only the generation 2 envelope", got)
	}
	data, _ := json.Marshal(got[0])
	var envelope map[string]any
	_ = json.Unmarshal(data, &envelope)
	if envelope["generation"] != float64(2) || envelope["profile_id"] != "default" {
		t.Fatalf("envelope JSON = %s", data)
	}
}

func TestResponseFinishingAfterReattachIsDropped(t *testing.T) {
	app, _, home := attachedApp(t)
	_, err := call(app, localapi.DefaultProfile, func(context.Context, *localclient.Client) (string, error) {
		if err := app.attach(home); err != nil {
			t.Fatal(err)
		}
		return "late", nil
	})
	var page localapi.Error
	if err == nil || json.Unmarshal([]byte(err.Error()), &page) != nil || page.Code != codeStaleGeneration || page.Retryable {
		t.Fatalf("stale response returned err %v", err)
	}

	reply, err := call(app, localapi.DefaultProfile, func(context.Context, *localclient.Client) (string, error) { return "fresh", nil })
	if err != nil || reply.Generation != 2 || reply.ProfileID != localapi.DefaultProfile || reply.Data != "fresh" {
		t.Fatalf("current response = %+v, %v", reply, err)
	}
}

func TestBindingsForwardTheProfile(t *testing.T) {
	app, _, _ := attachedApp(t)
	list, err := app.Conversations(localapi.DefaultProfile, "", 0, "")
	if err != nil || list.Generation != 1 || list.ProfileID != localapi.DefaultProfile || len(list.Data.Conversations) != 1 {
		t.Fatalf("Conversations = %+v, %v", list, err)
	}
	if _, err := app.Conversations("other", "", 0, ""); err == nil {
		t.Fatal("a profile the daemon does not serve answered")
	}
	profiles, err := app.Profiles()
	if err != nil || profiles.ProfileID != "" || len(profiles.Data.Profiles) != 1 || profiles.Data.Profiles[0].ID != "default" {
		t.Fatalf("Profiles = %+v, %v", profiles, err)
	}
}

func TestRenameConversationSendsTheRenameCommand(t *testing.T) {
	app, _, _ := attachedApp(t)
	reply, err := app.RenameConversation(localapi.DefaultProfile, "r1", "c1", "Release notes")
	if err != nil || reply.ProfileID != localapi.DefaultProfile {
		t.Fatalf("RenameConversation = %+v, %v", reply, err)
	}
	r := reply.Data
	if r.RequestID != "r1" || r.Type != localapi.CommandConversationRename || r.ConversationID != "c1" || r.Detail != `{"name":"Release notes"}` {
		t.Fatalf("command = %+v", r)
	}
}
