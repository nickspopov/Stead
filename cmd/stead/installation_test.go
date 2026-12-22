package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// runtimeRelease is a release directory with bundled interpreters.
func runtimeRelease(t *testing.T) string {
	t.Helper()
	release := filepath.Join(t.TempDir(), "release with spaces")
	for _, name := range []string{bundledPython, bundledNode} {
		path := filepath.Join(release, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho \"$@\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return release
}

func writeFileJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestUnsetInterpretersFollowTheRelease(t *testing.T) {
	first, second := runtimeRelease(t), runtimeRelease(t)
	root := t.TempDir()
	home := filepath.Join(root, "agents", "default")
	// The profile's own installation fields are stale; the host's win, as in stead host.
	writeFileJSON(t, filepath.Join(home, "config.json"), config{Python: "/old/python", Node: "/old/node", Repository: "/old"})
	for _, release := range []string{first, second} {
		writeFileJSON(t, filepath.Join(root, "host.json"), hostConfig{Repository: release, ClaudeCommand: "/c"})
		h, err := newHost(root)
		if err != nil || h.config.Python != filepath.Join(release, bundledPython) || h.config.Node != filepath.Join(release, bundledNode) {
			t.Fatalf("host: %v %+v", err, h)
		}
		c := config{Python: "/old/python", Node: "/old/node", Repository: "/old"}
		if err = applyInstallation(home, &c); err != nil || c.Python != h.config.Python || c.Node != h.config.Node || c.Repository != release || c.ClaudeCommand != "/c" {
			t.Fatalf("hosted agent: %v %+v", err, c)
		}
	}
	writeFileJSON(t, filepath.Join(root, "host.json"), hostConfig{Python: "/my/python", Node: "/my/node", Repository: "/no/runtime"})
	if h, err := newHost(root); err != nil || h.config.Python != "/my/python" || h.config.Node != "/my/node" {
		t.Fatalf("explicit paths: %v %+v", err, h)
	}
	// null, as stead-service switch --set-config python=null writes it, is unset.
	os.WriteFile(filepath.Join(root, "host.json"), []byte(fmt.Sprintf(`{"python":null,"node":null,"repository":%q}`, first)), 0600)
	if h, err := newHost(root); err != nil || h.config.Python != filepath.Join(first, bundledPython) || h.config.Node != filepath.Join(first, bundledNode) {
		t.Fatalf("null paths: %v %+v", err, h)
	}
	single := config{Repository: first, Node: "/my/node"}
	if err := applyInstallation(t.TempDir(), &single); err != nil || single.Python != filepath.Join(first, bundledPython) || single.Node != "/my/node" {
		t.Fatalf("single home: %v %+v", err, single)
	}
	single = config{Repository: "/no/runtime"}
	if err := applyInstallation(t.TempDir(), &single); err == nil || !strings.Contains(err.Error(), "/no/runtime/"+bundledPython) {
		t.Fatalf("missing runtime: %v", err)
	}
}

func TestHostServiceCommandUsesTheReleaseScript(t *testing.T) {
	release, root := runtimeRelease(t), t.TempDir()
	writeFileJSON(t, filepath.Join(root, "host.json"), hostConfig{Repository: release})
	var out, diagnostic bytes.Buffer
	if err := hostServiceCommand("stop", []string{"--root", root}, &out, &diagnostic); err != nil {
		t.Fatal(err, diagnostic.String())
	}
	if want := filepath.Join(release, "scripts", "stead-service") + " stop --root " + root + "\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestHostRunsWithoutABusyWebAddressAndRecovers(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	root := hostRoot(t, map[string]config{"default": {Provider: "fake", Model: "echo"}})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	listen := busy.Addr().String()
	h.config.Web, h.web.retry = &webConfig{Listen: listen}, 50*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	waitProfiles(t, newAPIClient(t, root), errc, func(p map[string]localapi.Profile) bool { return p["default"].State == profileRunning })
	status := func(asJSON bool) string {
		var out bytes.Buffer
		if err := rootStatus(&out, root, asJSON); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if text := status(false); !strings.Contains(text, "Web: not available, retrying: "+listen+" is in use by another program\n") {
		t.Fatalf("status: %s", text)
	}
	if text := status(true); !strings.Contains(text, fmt.Sprintf(`"web":{"listen":%q,"error":`, listen)) {
		t.Fatalf("JSON status: %s", text)
	}
	busy.Close()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(status(false), "Web: http://"+listen+"\n") {
		if time.Now().After(deadline) {
			t.Fatalf("no recovery: %s", status(false))
		}
		time.Sleep(20 * time.Millisecond)
	}
	response, err := http.Get("http://" + listen)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	cancel()
	<-errc
	if connection, err := net.Dial("tcp", listen); err == nil {
		connection.Close()
		t.Fatal("the gateway outlived its host")
	}
}

func TestWebTokenOfAHostedAgentGoesToTheRoot(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "agents", "default")
	writeFileJSON(t, filepath.Join(root, "host.json"), hostConfig{})
	writeFileJSON(t, filepath.Join(home, "config.json"), config{})
	var out bytes.Buffer
	if err := webCommandIO([]string{"token", "create", "phone", "--home", home}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "web-tokens.json")); err != nil {
		t.Fatal(err)
	}
}
