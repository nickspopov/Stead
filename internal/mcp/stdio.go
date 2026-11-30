package mcp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const stdioShutdownGrace = 250 * time.Millisecond

// ownedStdio retains the waitable leader until the final process-group signal.
// Nothing persists PID/PGID, and no group signal occurs after cmd.Wait reaps it.
type ownedStdio struct {
	cmd             *exec.Cmd
	mu              sync.Mutex
	started, closed bool
	stdin, stdout   *os.File
	stop, done      chan struct{}
}

func newOwnedStdio(cmd *exec.Cmd) *ownedStdio {
	return &ownedStdio{cmd: cmd, stop: make(chan struct{}), done: make(chan struct{})}
}
func (t *ownedStdio) Connect(ctx context.Context) (sdk.Connection, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.started {
		return nil, errors.New("stdio transport is closed or already started")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stdout, e := t.cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	stdin, e := t.cmd.StdinPipe()
	if e != nil {
		stdout.Close()
		return nil, e
	}
	t.stdout = stdout.(*os.File)
	t.stdin = stdin.(*os.File)
	t.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// nil stderr is /dev/null, avoiding inherited descendant copy-pipe waiters.
	t.cmd.Stderr = nil
	if e = t.cmd.Start(); e != nil {
		stdin.Close()
		stdout.Close()
		return nil, e
	}
	t.started = true
	go t.supervise()
	conn, e := (&sdk.IOTransport{Reader: stdout, Writer: stdin}).Connect(ctx)
	if e != nil {
		return nil, e
	}
	return &ownedStdioConnection{Connection: conn, owner: t}, nil
}
func (t *ownedStdio) supervise() {
	defer close(t.done)
	pid := t.cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- observeStdioExit(pid) }()
	select {
	case <-exited:
		// Leader is still waitable here, pinning group identity even if descendants
		// redirected stdio or ignore TERM. Signal before reaping, never afterwards.
	case <-t.stop:
		eof := time.NewTimer(stdioShutdownGrace)
		select {
		case <-exited:
			if !eof.Stop() {
				<-eof.C
			}
		case <-eof.C:
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			// Keep the leader unreaped for the complete grace, even when TERM exits it.
			timer := time.NewTimer(stdioShutdownGrace)
			<-timer.C
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = t.cmd.Wait()
}
func (t *ownedStdio) Close() error {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		if t.started {
			_ = t.stdin.Close()
			close(t.stop)
		} else {
			close(t.done)
		}
	}
	done := t.done
	t.mu.Unlock()
	<-done
	return nil
}

type ownedStdioConnection struct {
	sdk.Connection
	owner *ownedStdio
	once  sync.Once
	err   error
}

func (c *ownedStdioConnection) Close() error {
	c.once.Do(func() { c.err = errors.Join(c.Connection.Close(), c.owner.Close()) })
	return c.err
}
