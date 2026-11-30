package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pythonPath(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("STEAD_TEST_PYTHON"); path != "" {
		return path
	}
	path, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	return path
}

func startKernel(t *testing.T) *Kernel {
	t.Helper()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	k, err := Start(ctx, pythonPath(t), script)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Close() })
	return k
}

func run(t *testing.T, k *Kernel, code string) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := k.Execute(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPersistentNamespaceAndAwait(t *testing.T) {
	k := startKernel(t)
	result := run(t, k, "import asyncio\nx = 40\nprint('hello')\nx + 2")
	if result.Stdout != "hello\n" || result.Value != "42" || result.Error != "" {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "await asyncio.sleep(0)\nx += 1\nx")
	if result.Value != "41" || result.Error != "" {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "task = asyncio.create_task(asyncio.sleep(0.01, result=x))\nawait task")
	if result.Value != "41" || result.Error != "" {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "task")
	if !strings.HasPrefix(result.Value, "<Task finished") {
		t.Fatalf("task was implicitly awaited: %+v", result)
	}
	result = run(t, k, "_")
	if !strings.HasPrefix(result.Value, "<Task finished") {
		t.Fatalf("last result missing: %+v", result)
	}
}

func TestFutureFlagsPersistBetweenCells(t *testing.T) {
	k := startKernel(t)
	if result := run(t, k, "from __future__ import annotations\nx: Undefined = 1"); result.Error != "" {
		t.Fatal(result.Error)
	}
	result := run(t, k, "y: AlsoUndefined = 2\n__annotations__['y']")
	if result.Error != "" || result.Value != "'AlsoUndefined'" {
		t.Fatalf("%+v", result)
	}
}

func TestExceptionsAndIncompleteCells(t *testing.T) {
	k := startKernel(t)
	for _, code := range []string{"1/0", "def incomplete(", "raise SystemExit(9)", "raise KeyboardInterrupt()"} {
		result := run(t, k, code)
		if result.Error == "" {
			t.Fatalf("missing exception for %q: %+v", code, result)
		}
	}
	result := run(t, k, "40 + 2")
	if result.Value != "42" {
		t.Fatalf("exception killed namespace: %+v", result)
	}
	result = run(t, k, "not_created = 3\n(yield 2)")
	if !strings.Contains(result.Error, "SyntaxError") {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "'not_created' in globals()")
	if result.Value != "False" {
		t.Fatalf("invalid cell partially ran: %+v", result)
	}
}

func TestRawOutputCannotForgeProtocolAndIsBounded(t *testing.T) {
	k := startKernel(t)
	code := "import os, sys\nos.write(1, b'\\x00\\x00\\x00\\x02{}')\nprint('out')\nprint('err', file=sys.stderr)\nos.write(2, b'rawerr')\n42"
	result := run(t, k, code)
	if result.Value != "42" || result.Stdout != "\x00\x00\x00\x02{}out\n" || result.Stderr != "err\nrawerr" {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "print('界' * 100000)\nos.write(2, b'z' * 200000)\n'v' * 200000")
	for name, field := range map[string]string{"stdout": result.Stdout, "stderr": result.Stderr, "value": result.Value} {
		if len(field) > MaxOutputBytes || !strings.HasSuffix(field, "[output truncated]") {
			t.Fatalf("%s length=%d", name, len(field))
		}
	}
	result = run(t, k, "raise ValueError('e' * 200000)")
	if len(result.Error) > MaxOutputBytes || !strings.HasSuffix(result.Error, "[output truncated]") {
		t.Fatal("unbounded exception")
	}
	result = run(t, k, "raise ValueError(chr(0xd800) * 60000)")
	if result.Error == "" || len(result.Error) > MaxOutputBytes {
		t.Fatal("surrogate exception was not bounded")
	}
	result = run(t, k, "print('after')")
	if result.Stdout != "after\n" || result.Error != "" {
		t.Fatalf("capture leaked: %+v", result)
	}
}

func TestProviderSecretsNotInherited(t *testing.T) {
	t.Setenv("KIMI_API_KEY", "test-not-a-real-key")
	t.Setenv("OPENAI_API_KEY", "test-not-a-real-key")
	t.Setenv("SLACK_BOT_TOKEN", "test-not-a-real-token")
	t.Setenv("DOPPLER_TOKEN", "test-not-a-real-token")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-not-a-real-key")
	t.Setenv("PYTHONPATH", "/not/a/real/path")
	k := startKernel(t)
	result := run(t, k, "import os\n[k for k in ('KIMI_API_KEY', 'OPENAI_API_KEY', 'SLACK_BOT_TOKEN', 'DOPPLER_TOKEN', 'AWS_SECRET_ACCESS_KEY', 'PYTHONPATH') if k in os.environ]")
	if result.Value != "[]" {
		t.Fatalf("%+v", result)
	}
}

func TestCancelFencesKernelAndChildProcess(t *testing.T) {
	k := startKernel(t)
	directory := t.TempDir()
	started := filepath.Join(directory, "started")
	late := filepath.Join(directory, "late")
	childCode := fmt.Sprintf("import time; from pathlib import Path; time.sleep(0.8); Path(%q).write_text('bad')", late)
	code := fmt.Sprintf("import subprocess, sys, time\nfrom pathlib import Path\nsubprocess.Popen([sys.executable, '-c', %q])\nPath(%q).write_text('ready')\ntime.sleep(20)", childCode, started)
	ctx, cancel := context.WithCancel(context.Background())
	completed := make(chan error, 1)
	go func() { _, err := k.Execute(ctx, code); completed <- err }()
	waitForFile(t, started)
	cancel()
	select {
	case err := <-completed:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not stop kernel")
	}
	if _, err := k.Execute(context.Background(), "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	// Wait past the child's attempted side effect, not as orchestration polling.
	<-time.After(time.Second)
	if _, err := os.Stat(late); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("child survived cancellation", err)
	}
	select {
	case <-k.waitDone:
	default:
		t.Fatal("worker not reaped")
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("cell never started")
		case <-tick.C:
		}
	}
}

func TestCloseInterruptsCell(t *testing.T) {
	k := startKernel(t)
	marker := filepath.Join(t.TempDir(), "started")
	completed := make(chan error, 1)
	go func() {
		_, err := k.Execute(context.Background(), fmt.Sprintf("from pathlib import Path\nimport time\nPath(%q).write_text('ready')\ntime.sleep(20)", marker))
		completed <- err
	}()
	waitForFile(t, marker)
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-completed:
		if !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not interrupt")
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundChildDoesNotHoldCaptureOpen(t *testing.T) {
	k := startKernel(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := k.Execute(ctx, "import subprocess, sys\nchild = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(20)'])\n42")
	if err != nil || result.Value != "42" {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestConcurrentCellsAreSequential(t *testing.T) {
	k := startKernel(t)
	if result := run(t, k, "counter = 0"); result.Error != "" {
		t.Fatal(result.Error)
	}
	const cells = 8
	results := make(chan Result, cells)
	failures := make(chan error, cells)
	for range cells {
		go func() {
			result, err := k.Execute(context.Background(), "counter += 1\ncounter")
			results <- result
			failures <- err
		}()
	}
	seen := map[string]bool{}
	for range cells {
		result := <-results
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
		if result.Error != "" || seen[result.Value] {
			t.Fatalf("non-sequential cell: %+v", result)
		}
		seen[result.Value] = true
	}
	if result := run(t, k, "counter"); result.Value != "8" {
		t.Fatal(result)
	}
}

func TestInputBoundDoesNotKillKernel(t *testing.T) {
	k := startKernel(t)
	if _, err := k.Execute(context.Background(), strings.Repeat("x", MaxCodeBytes+1)); err == nil {
		t.Fatal("oversized cell accepted")
	}
	if result := run(t, k, "42"); result.Value != "42" {
		t.Fatal(result)
	}
}

func TestUnexpectedWorkerExitFencesKernel(t *testing.T) {
	k := startKernel(t)
	if _, err := k.Execute(context.Background(), "import os; os._exit(7)"); err == nil {
		t.Fatal("worker exit was successful")
	}
	if _, err := k.Execute(context.Background(), "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestFrameBoundsAndIncompleteMessages(t *testing.T) {
	cases := [][]byte{{}, {0, 0}, {0, 0, 0, 0}, {0, 0, 0, 2, '{'}}
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, MaxFrameBytes+1)
	cases = append(cases, header)
	for _, data := range cases {
		if _, err := readFrame(bytes.NewReader(data)); err == nil {
			t.Fatalf("accepted %v", data)
		}
	}
	var buffer bytes.Buffer
	if err := writeFrame(&buffer, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	data, err := readFrame(&buffer)
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("%s %v", data, err)
	}
	if err := writeFrame(io.Discard, make([]byte, MaxFrameBytes+1)); err == nil {
		t.Fatal("oversize frame accepted")
	}
}

func TestMalformedWorkerResponseFencesKernel(t *testing.T) {
	script := filepath.Join(t.TempDir(), "bad.py")
	source := "import os, struct\nr=os.fdopen(3, 'rb', buffering=0)\nw=os.fdopen(4, 'wb', buffering=0)\nb=b'{\"kind\":\"ready\",\"version\":1}'\nw.write(struct.pack('>I',len(b))+b)\nr.read(4)\nw.write(struct.pack('>I',1)+b'{')\n"
	if err := os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	k, err := Start(ctx, pythonPath(t), script)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if _, err := k.Execute(ctx, "42"); err == nil {
		t.Fatal("malformed JSON accepted")
	}
	if _, err := k.Execute(ctx, "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
