package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/nickspopov/stead/internal/memory"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryRemoteLifecycle(t *testing.T) {
	dir := t.TempDir()
	mem, err := memory.Open(filepath.Join(dir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	head, err := mem.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	lookups := 0
	command := func(args ...string) error {
		out.Reset()
		return memoryRemoteCommand(ctx, args, &out, io.Discard, func(_ context.Context, repo string) (int64, error) {
			lookups++
			if repo != "example/backup" {
				return 0, errors.New("not private")
			}
			return 89, nil
		})
	}
	set := func(repo, sha string) error {
		return command("set", "--home", dir, "--repo", repo, "--confirm-history", sha)
	}
	if command("set", "--repo", "example/backup", "--confirm-history", head) == nil || set("example/backup", "bad") == nil || set("https://example.invalid", "bad") == nil || lookups != 0 {
		t.Fatal("accepted an unsafe or implicit target")
	}
	if set("example/public", head) == nil {
		t.Fatal("failed verification accepted")
	}
	pushes := make(chan string, 5)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchMemoryRemote(ctx, dir, mem, func(_ context.Context, repo string, id int64, sha string) error {
			if repo != "example/backup" || id != 89 {
				t.Errorf("unexpected destination")
			}
			pushes <- sha
			return nil
		}, 10*time.Millisecond)
	}()
	defer func() { cancel(); <-done }()
	if err = set("example/backup", head); err != nil {
		t.Fatal(err)
	}
	if set("example/backup", head) == nil {
		t.Error("silently replaced destination")
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-pushes:
			if got != want {
				t.Fatalf("pushed %s, expected %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no push")
		}
	}
	expect(head)
	if err = mem.Write(ctx, "example.md", "synthetic", "test"); err != nil {
		t.Fatal(err)
	}
	next, err := mem.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expect(next)
	deadline := time.Now().Add(4 * time.Second)
	for {
		if err = command("status", "--home", dir); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), next) == 2 && strings.Contains(out.String(), "Push confirmed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	copyHome := t.TempDir()
	data, err := os.ReadFile(filepath.Join(dir, remoteFile))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(copyHome, remoteFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readDestination(copyHome); err == nil {
		t.Fatal("copied home inherits a backup")
	}
	if err = command("off", "--home", dir); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "example.md", "after off", "test"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pushes:
		t.Fatal("pushed after off")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestMemoryRemoteOffDuringSetup(t *testing.T) {
	dir := t.TempDir()
	mem, err := memory.Open(filepath.Join(dir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	rev, err := mem.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- memoryRemoteCommand(ctx, []string{"set", "--home", dir, "--repo", "example/backup", "--confirm-history", rev}, io.Discard, io.Discard, func(context.Context, string) (int64, error) { close(entered); <-release; return 12, nil })
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("setup did not verify: %v", err)
	}
	off := make(chan error, 1)
	go func() { off <- memoryRemoteCommand(ctx, []string{"off", "--home", dir}, io.Discard, io.Discard, nil) }()
	select {
	case err := <-off:
		close(release)
		<-done
		t.Fatalf("off returned while setup could still enable backup: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = <-off; err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(dir, remoteFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup left enabled: %v", err)
	}
}
