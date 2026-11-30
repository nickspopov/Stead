package localclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func listen(t *testing.T, path string, mode os.FileMode, handler http.Handler) {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
}

func TestRefusesUnsafeEndpoints(t *testing.T) {
	dir := shortDir(t)
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSocket(plain); err == nil {
		t.Fatal("regular file accepted as endpoint")
	}
	open := filepath.Join(dir, "open.sock")
	listen(t, open, 0666, http.NotFoundHandler())
	if _, err := NewSocket(open); err == nil {
		t.Fatal("world-writable socket accepted")
	}
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSocket(link); err == nil {
		t.Fatal("symlink accepted as endpoint")
	}
}

func TestStructuredErrorsAndTransportFailuresDiffer(t *testing.T) {
	socket := filepath.Join(shortDir(t), "api.sock")
	listen(t, socket, 0600, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/profiles/default/commands" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"read_only","message":"slack conversation","retryable":false,"details":{"origin":"slack"}}`)
	}))
	c, err := NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Submit(context.Background(), "r1", "conv", "hi", localapi.ModeFollowUp)
	if err == nil || !strings.Contains(err.Error(), "unscoped") {
		t.Fatalf("unscoped submit err = %v", err)
	}
	_, err = c.Profile(localapi.DefaultProfile).Submit(context.Background(), "r1", "conv", "hi", localapi.ModeFollowUp)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != 403 || apiErr.Code != localapi.CodeReadOnly || apiErr.Details["origin"] != "slack" {
		t.Fatalf("err = %#v", err)
	}
	os.Remove(socket)
	c.Close()
	_, err = c.Info(context.Background())
	if err == nil || errors.As(err, &apiErr) {
		t.Fatalf("transport failure must be a plain error, got %#v", err)
	}
}

// TestSubscribeReconnectsAndSignalsResync: every connection is announced so
// the consumer refetches its snapshot; nothing is resubmitted.
func TestSubscribeReconnectsAndSignalsResync(t *testing.T) {
	socket := filepath.Join(shortDir(t), "api.sock")
	var connections atomic.Int64
	listen(t, socket, 0600, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/events" || r.URL.Query().Get("conversation_id") != "conv" {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		n := connections.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, ": connected\n\nid: i:%d\ndata: {\"seq\":%d,\"cursor\":\"i:%d\",\"conversation_id\":\"conv\",\"kind\":\"run.started\",\"payload\":{\"run_id\":\"r\"}}\n\n", n, n, n)
		fmt.Fprint(w, "data: {\"kind\":\"resync\",\"payload\":{\"reason\":\"slow_reader\"}}\n\n")
	}))
	c, err := NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	updates := c.Subscribe(ctx, "conv")
	var states, kinds []string
	timeout := time.After(10 * time.Second)
	for len(states) < 4 {
		select {
		case u := <-updates:
			if u.Event != nil {
				kinds = append(kinds, u.Event.Kind)
			} else {
				states = append(states, u.State)
			}
		case <-timeout:
			t.Fatalf("states=%v kinds=%v", states, kinds)
		}
	}
	want := []string{StateConnected, StateReconnecting, StateConnected, StateReconnecting}
	for i := range want {
		if states[i] != want[i] {
			t.Fatalf("states=%v", states)
		}
	}
	if len(kinds) < 2 || kinds[0] != localapi.EventRunStarted || kinds[1] != localapi.EventResync {
		t.Fatalf("kinds=%v", kinds)
	}
	cancel()
	for range updates {
	}
}
