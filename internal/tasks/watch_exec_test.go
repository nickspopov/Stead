package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeWatchScript(t *testing.T, body string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "observe")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func execWatchStdout(t *testing.T, target string) string {
	t.Helper()
	got, err := observeExecWatch(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExecWatchReturnsExactStdout(t *testing.T) {
	target := writeWatchScript(t, `printf 'h\303\251llo\n\n'; echo noise >&2; if read line; then echo stdin; fi`)
	if got := execWatchStdout(t, target); got != "héllo\n\n" {
		t.Fatalf("stdout = %q", got)
	}
	exact := writeWatchScript(t, "head -c 65536 /dev/zero")
	if got := execWatchStdout(t, exact); len(got) != maxWatchExecOutput {
		t.Fatalf("stdout length = %d; want %d", len(got), maxWatchExecOutput)
	}
}

func TestExecWatchUsesWorkerEnvironmentAndTargetDirectory(t *testing.T) {
	t.Setenv("STEAD_WATCH_EXEC_SECRET", "hidden")
	target := writeWatchScript(t, `pwd -P; printf '%s' "${STEAD_WATCH_EXEC_SECRET-unset}"`)
	if got, want := execWatchStdout(t, target), filepath.Dir(target)+"\nunset"; got != want {
		t.Fatalf("stdout = %q; want %q", got, want)
	}

}

func TestExecWatchFailuresDoNotLeakOutput(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(writeWatchScript(t, "echo ok"), link); err != nil {
		t.Fatal(err)
	}
	notExecutable := writeWatchScript(t, "echo ok")
	if err := os.Chmod(notExecutable, 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"missing":        filepath.Join(t.TempDir(), "missing"),
		"directory":      t.TempDir(),
		"symlink":        link,
		"not executable": notExecutable,
		"nonzero":        writeWatchScript(t, "echo SECRET; echo SECRET >&2; exit 3"),
		"invalid UTF-8":  writeWatchScript(t, `printf 'SECRET\377'`),
		"overflow":       writeWatchScript(t, "while :; do echo SECRET; done"),
	} {
		got, err := observeExecWatch(context.Background(), target)
		if err == nil || got != "" || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: observeExecWatch = %q, %v; want error without output", name, got, err)
		}
	}
}

func TestExecWatchCancelKillsGroupHoldingPipe(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The leader exits at once while a descendant keeps stdout open.
	target := writeWatchScript(t, "sleep 60 &\necho $! > "+pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := observeExecWatch(ctx, target)
		done <- err
	}()
	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("descendant did not start")
		}
		data, _ := os.ReadFile(pidFile)
		if strings.HasSuffix(string(data), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	select {
	case err := <-done:
		t.Fatalf("observeExecWatch returned %v while stdout was open", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v; want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("observeExecWatch did not return after cancellation")
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d survived cancellation", pid)
		}
	}
}
