package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func shortHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Cleanup(func() {
		socket, err := SocketPath(home)
		if err == nil {
			os.RemoveAll(filepath.Dir(socket))
		}
	})
	return home
}

func TestExclusiveOwner(t *testing.T) {
	home := shortHome(t)
	first, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Acquire(home); !errors.Is(err, ErrOwned) {
		t.Fatalf("second owner: %v", err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
}

func TestStatusAndStopIntent(t *testing.T) {
	home := shortHome(t)
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err = owner.WriteStatus(Status{Mode: "slack", State: "running", Intent: "running"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stopped := make(chan struct{}, 1)
	if err = owner.StartControl(ctx, Controls{Stop: func() { stopped <- struct{}{} }, Restart: func() { t.Error("stopped service must not restart") }}); err != nil {
		t.Fatal(err)
	}
	status, err := Request(ctx, home, "status")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Running || status.PID != os.Getpid() || status.Mode != "slack" {
		t.Fatalf("bad status: %+v", status)
	}
	socket, err := SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	mode, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if mode.Mode().Perm() != 0600 {
		t.Fatalf("socket permissions: %o", mode.Mode().Perm())
	}
	status, err = Request(ctx, home, "stop")
	if err != nil {
		t.Fatal(err)
	}
	if status.Intent != "stopped" || status.State != "stopping" {
		t.Fatalf("stop ack: %+v", status)
	}
	if _, err := Request(ctx, home, "restart"); err == nil {
		t.Fatal("restart reversed intentional stop")
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = owner.Close(); err != nil {
		t.Fatal(err)
	}
	status, err = ReadStatus(home)
	if err != nil {
		t.Fatal(err)
	}
	if status.Running || status.Intent != "stopped" || status.State != "stopped" {
		t.Fatalf("shutdown: %+v", status)
	}
	// A stopped autostart invocation must not erase intentional stop on Close.
	next, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Close(); err != nil {
		t.Fatal(err)
	}
	status, err = ReadStatus(home)
	if err != nil {
		t.Fatal(err)
	}
	if status.Intent != "stopped" {
		t.Fatalf("intent changed after stopped startup: %+v", status)
	}
}

func TestRestartAndStaleSocket(t *testing.T) {
	home := shortHome(t)
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	socket, err := SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(socket, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	restarted := make(chan struct{}, 1)
	if err = owner.StartControl(ctx, Controls{Restart: func() { restarted <- struct{}{} }}); err != nil {
		t.Fatal(err)
	}
	status, err := Request(ctx, home, "restart")
	if err != nil {
		t.Fatal(err)
	}
	if status.Intent != "running" || status.State != "restarting" {
		t.Fatalf("restart ack: %+v", status)
	}
	select {
	case <-restarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = Request(ctx, home, "stop"); err == nil {
		t.Fatal("unavailable stop accepted")
	}
}

func TestReadStatusProbesOwner(t *testing.T) {
	home := shortHome(t)
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = owner.WriteStatus(Status{State: "running"}); err != nil {
		t.Fatal(err)
	}
	status, err := ReadStatus(home)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Running {
		t.Fatal("live lock not detected")
	}
	// Simulate a crash: leave the previous status snapshot but release the lock.
	if err = owner.lock.Close(); err != nil {
		t.Fatal(err)
	}
	close(owner.done)
	owner.closed = true
	status, err = ReadStatus(home)
	if err != nil {
		t.Fatal(err)
	}
	if status.Running || status.State != "not-running" {
		t.Fatalf("stale status: %+v", status)
	}
}

func TestLongHomeControlsAndCanonicalAlias(t *testing.T) {
	home := filepath.Join(shortHome(t), strings.Repeat("long-home-", 20))
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	socket, err := SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(socket)) })
	if len(socket) > 103 {
		t.Fatalf("socket too long: %d %s", len(socket), socket)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	aliasSocket, err := SocketPath(alias)
	if err != nil {
		t.Fatal(err)
	}
	if aliasSocket != socket {
		t.Fatalf("canonical alias differs: %s vs %s", aliasSocket, socket)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := owner.StartControl(ctx, Controls{Stop: func() {}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Request(ctx, alias, "status"); err != nil {
		t.Fatal(err)
	}
	if _, err := Request(ctx, home, "stop"); err != nil {
		t.Fatal(err)
	}
}

func TestSocketDirectoryAndSocketRejectSymlinks(t *testing.T) {
	home := shortHome(t)
	socket, err := SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(socket)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := SocketPath(home); err == nil {
		t.Fatal("socket directory symlink accepted")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	socket, err = SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := SocketPath(home); err == nil {
		t.Fatal("public socket directory accepted")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "target"), socket); err != nil {
		t.Fatal(err)
	}
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := owner.StartControl(context.Background(), Controls{}); err == nil {
		t.Fatal("socket symlink accepted by server")
	}
	if _, err := Request(context.Background(), home, "status"); err == nil {
		t.Fatal("socket symlink accepted by client")
	}
}

func TestDynamicStatusDetails(t *testing.T) {
	home := shortHome(t)
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connected := false
	var mu sync.Mutex
	if err := owner.StartControl(ctx, Controls{Status: func(ctx context.Context) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return map[string]bool{"connected": connected}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	status, err := Request(ctx, home, "status")
	if err != nil {
		t.Fatal(err)
	}
	if status.Details.(map[string]any)["connected"] != false {
		t.Fatalf("unexpected details: %#v", status.Details)
	}
	mu.Lock()
	connected = true
	mu.Unlock()
	status, err = Request(ctx, home, "status")
	if err != nil {
		t.Fatal(err)
	}
	if status.Details.(map[string]any)["connected"] != true {
		t.Fatalf("stale details: %#v", status.Details)
	}
	if err := owner.WriteStatus(status); err != nil {
		t.Fatal(err)
	}
	persisted, err := ReadStatus(home)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Details != nil {
		t.Fatal("live diagnostics persisted as readiness")
	}
}

func TestStatusDetailsFailureIsVisible(t *testing.T) {
	home := shortHome(t)
	owner, err := Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := owner.StartControl(ctx, Controls{Status: func(context.Context) (any, error) { return nil, errors.New("private failure detail") }}); err != nil {
		t.Fatal(err)
	}
	if _, err := Request(ctx, home, "status"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("expected visible diagnostics error: %v", err)
	}
}
