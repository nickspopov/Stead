package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/kernel"
)

const (
	maxWatchExecOutput = 64 << 10
	watchExecTimeout   = 30 * time.Second
)

// observeExecWatch runs target without a shell, arguments or stdin and returns
// its stdout. Output is returned only after the stdout pipe closes and the
// process exits with status zero.
func observeExecWatch(ctx context.Context, target string) (string, error) {
	info, err := os.Lstat(target)
	if err != nil {
		return "", fmt.Errorf("tasks: stat exec watch target: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("tasks: exec watch target must be a regular file (not a symlink)")
	}
	ctx, cancel := context.WithTimeout(ctx, watchExecTimeout)
	defer cancel()

	reader, writer, err := os.Pipe()
	if err != nil {
		return "", fmt.Errorf("tasks: create exec watch pipe: %w", err)
	}
	defer reader.Close()
	cmd := exec.Command(target)
	cmd.Dir = filepath.Dir(target)
	cmd.Env = kernel.WorkerEnvironment()
	cmd.Stdout = writer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	writer.Close()
	if err != nil {
		return "", fmt.Errorf("tasks: start exec watch: %w", err)
	}
	// Descendants may outlive the leader and hold the pipe open; the deferred
	// reader.Close above unblocks the read once the group is killed.
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	type readResult struct {
		data []byte
		err  error
	}
	output := make(chan readResult, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(reader, maxWatchExecOutput+1))
		output <- readResult{data, err}
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	var stdout []byte
	for pending := 2; pending > 0; pending-- {
		select {
		case result := <-output:
			if result.err != nil {
				return "", fmt.Errorf("tasks: read exec watch output: %w", result.err)
			}
			if len(result.data) > maxWatchExecOutput {
				return "", fmt.Errorf("tasks: exec watch output exceeds %d bytes", maxWatchExecOutput)
			}
			stdout = result.data
		case err := <-exited:
			if err != nil {
				return "", fmt.Errorf("tasks: exec watch: %w", err)
			}
		case <-ctx.Done():
			return "", fmt.Errorf("tasks: exec watch: %w", ctx.Err())
		}
	}
	if !utf8.Valid(stdout) {
		return "", errors.New("tasks: exec watch output is not valid UTF-8")
	}
	return string(stdout), nil
}
