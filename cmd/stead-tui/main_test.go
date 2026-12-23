package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/service"
)

// An installed agent has no socket of its own: the TUI attaches to its host.
func TestAttachFindsTheHostOfAnAgent(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "stead-tui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	home := filepath.Join(root, "agents", "research")
	if err = os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err = attach(home); err == nil || !strings.Contains(err.Error(), "stead daemon --home "+home) {
		t.Fatalf("standalone home: %v", err)
	}
	if err = os.WriteFile(filepath.Join(root, "host.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{home, root} {
		if _, _, err = attach(path); err == nil || !strings.HasSuffix(err.Error(), "stead host start") {
			t.Fatalf("%s: %v", path, err)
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
	defer listener.Close()
	if err = os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{home: "research", root: "default"} {
		client, profile, err := attach(path)
		if err != nil || profile != want {
			t.Fatalf("%s: profile %q, %v", path, profile, err)
		}
		client.Close()
	}
}
