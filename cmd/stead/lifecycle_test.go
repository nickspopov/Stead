package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShutdownIsBounded(t *testing.T) {
	saved := shutdownBound
	shutdownBound = 100 * time.Millisecond
	t.Cleanup(func() { shutdownBound = saved })
	var closed []string
	d := &daemonRuntime{}
	d.defer_("first", func() { closed = append(closed, "first") })
	d.defer_("hung", func() { select {} })
	d.defer_("last", func() { closed = append(closed, "last") })
	started := time.Now()
	d.Close()
	if took := time.Since(started); took > 2*time.Second || strings.Join(closed, ",") != "last,first" {
		t.Fatalf("Close took %v, closed %v", took, closed)
	}
	// A hosted profile keeps its lock until cleanup really ends: no bound.
	hosted := &daemonRuntime{command: "host"}
	slow := false
	hosted.defer_("slow", func() { time.Sleep(3 * shutdownBound); slow = true })
	hosted.Close()
	if !slow {
		t.Fatal("hosted Close returned before its closer finished")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started = time.Now()
	if err := runBounded(ctx, "transport", func(context.Context) error { select {} }); err != nil || time.Since(started) > 2*time.Second {
		t.Fatalf("runBounded: %v after %v", err, time.Since(started))
	}
	failed := errors.New("failed")
	if err := runBounded(context.Background(), "transport", func(context.Context) error { return failed }); err != failed {
		t.Fatalf("runBounded error: %v", err)
	}
}

func TestStartAndRestartStartADownService(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	calls := filepath.Join(repo, "calls")
	os.MkdirAll(filepath.Join(repo, "scripts"), 0700)
	os.WriteFile(filepath.Join(repo, "scripts", "stead-service"), []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\necho Start requested.\n"), 0700)
	os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"python":"/bin/sh","node":"node","repository":"`+repo+`"}`), 0600)
	for _, command := range []string{"start", "restart"} {
		var out, diagnostic bytes.Buffer
		if err := serviceCommand(command, home, &out, &diagnostic); err != nil || !strings.Contains(out.String(), "Start requested.") {
			t.Fatalf("%s: %v %q %q", command, err, out.String(), diagnostic.String())
		}
	}
	data, _ := os.ReadFile(calls)
	if want := "start --home " + home + "\n"; string(data) != want+want {
		t.Fatalf("stead-service calls %q", data)
	}
	if err := serviceCommand("stop", home, io.Discard, io.Discard); err == nil {
		t.Fatal("stop of a down daemon succeeded")
	}
}
