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
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

// A profile directory under a host root attaches to the root's socket with
// that profile selected, and the lifecycle bindings reach the frozen routes
// of the host HTTP API with the bodies the host expects.
func TestRootAttachAndProfileLifecycleRoutes(t *testing.T) {
	root := t.TempDir()
	for path, data := range map[string]string{"host.json": "{}", "agents/kira/config.json": "{}"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	socket, err := service.SocketPath(root)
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
	var mu sync.Mutex
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles/", record(&mu, &seen))
	mux.HandleFunc("/v1/profiles", record(&mu, &seen))
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Close()
		os.RemoveAll(filepath.Dir(socket))
	})

	app := newApp("", filepath.Join(t.TempDir(), "home"))
	app.ctx = context.Background()
	app.emit = func(Update) {}
	if err := app.attach(filepath.Join(root, "agents", "kira")); err != nil {
		t.Fatal(err)
	}
	defer app.shutdown(context.Background())
	if state := app.Home(); state.Home != root || !state.Root || state.Profile != "kira" || state.Error != "" {
		t.Fatalf("Home() = %+v", state)
	}

	if _, err := app.CreateProfile("kira", "Kira", "research", "anthropic/claude-opus-5-5", true); err != nil {
		t.Fatal(err)
	}
	if _, err := app.CreateProfile("", "Scout", "", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RenameProfile("kira", "Kira R"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "stop", "restart"} {
		if reply, err := app.ProfileLifecycle("kira", action); err != nil || reply.Data.ID != "kira" || reply.ProfileID != "" {
			t.Fatalf("%s = %+v, %v", action, reply, err)
		}
	}
	if _, err := app.ProfileLifecycle("kira", "../conversations"); err == nil || !strings.Contains(err.Error(), localapi.CodeInvalidRequest) {
		t.Fatalf("unknown action error = %v", err)
	}
	if reply, err := app.ArchiveProfile("kira"); err != nil || reply.Data.Archive != "kira-20261129T224600Z" {
		t.Fatalf("archive = %+v, %v", reply, err)
	}
	want := []string{
		`POST /v1/profiles {"name":"Kira","id":"kira","role":"research","model":"anthropic/claude-opus-5-5","copy":["human.md"]}`,
		`POST /v1/profiles {"name":"Scout","copy":[]}`,
		`PATCH /v1/profiles/kira {"name":"Kira R"}`,
		"POST /v1/profiles/kira/start ",
		"POST /v1/profiles/kira/stop ",
		"POST /v1/profiles/kira/restart ",
		"DELETE /v1/profiles/kira ",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func record(mu *sync.Mutex, seen *[]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		mu.Unlock()
		if r.Method == http.MethodDelete {
			json.NewEncoder(w).Encode(map[string]string{"id": "kira", "archive": "kira-20261129T224600Z"})
			return
		}
		json.NewEncoder(w).Encode(localapi.Profile{ID: "kira", Name: "Kira", State: "running"})
	}
}
