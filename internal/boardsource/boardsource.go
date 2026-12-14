// Package boardsource runs board data sources and caches their last good JSON.
// Runs happen only when a caller asks for data; there is no background schedule.
package boardsource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/store"
)

const (
	MaxOutput      = 256 << 10
	DefaultTimeout = 10
	MaxTimeout     = 300
	maxRunning     = 4
	statePrefix    = "boardsource:"
)

// Spec describes one source: either an argv Command or inline Python code.
// Refresh is the minimum age in seconds before a pull reruns it; 0 means manual
// only. Generation distinguishes revisions that keep the same key.
type Spec struct {
	Command    []string
	Python     string
	Dir        string
	Refresh    int
	Timeout    int
	Generation string
}

func (s Spec) Validate() error {
	if (len(s.Command) == 0) == (s.Python == "") {
		return errors.New("boardsource: exactly one of command or python is required")
	}
	if len(s.Command) > 0 && s.Command[0] == "" {
		return errors.New("boardsource: empty command")
	}
	if s.Dir != "" && !filepath.IsAbs(s.Dir) {
		return errors.New("boardsource: dir must be absolute")
	}
	if s.Refresh < 0 {
		return errors.New("boardsource: refresh must not be negative")
	}
	if s.Timeout < 0 || s.Timeout > MaxTimeout {
		return fmt.Errorf("boardsource: timeout must be between 0 and %d seconds", MaxTimeout)
	}
	return nil
}

func (s Spec) hash() string {
	identity, _ := json.Marshal([]any{s.Command, s.Python, s.Dir, s.Timeout, s.Generation})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

type Snapshot struct {
	Data      json.RawMessage
	UpdatedAt string
	Error     string
	Running   bool
}

type record struct {
	Spec      string          `json:"spec"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt string          `json:"updated_at"`
}

type entry struct {
	hash      string
	snapshot  Snapshot
	attempted time.Time
	cancel    context.CancelFunc
}

type Manager struct {
	// Env is appended to the worker environment of every run. Set it before
	// the first Get.
	Env []string

	db      *store.Store
	python  string
	ctx     context.Context
	stop    context.CancelFunc
	slots   chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
	entries map[string]*entry
}

// New returns a manager that runs inline sources with the configured interpreter.
func New(db *store.Store, python string) *Manager {
	ctx, stop := context.WithCancel(context.Background())
	return &Manager{db: db, python: python, ctx: ctx, stop: stop,
		slots: make(chan struct{}, maxRunning), entries: make(map[string]*entry)}
}

// Close cancels running sources and waits for them to stop.
func (m *Manager) Close() {
	m.mu.Lock()
	m.stop()
	m.mu.Unlock()
	m.wg.Wait()
}

// Get returns the cached snapshot for key without waiting for a run. It starts
// a run when force is set, when the source has never run, or when the last
// attempt is older than Refresh; a run already in progress is not repeated.
func (m *Manager) Get(ctx context.Context, key string, s Spec, force bool) (Snapshot, error) {
	if key == "" {
		return Snapshot{}, errors.New("boardsource: empty key")
	}
	if err := s.Validate(); err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return Snapshot{}, errors.New("boardsource: manager closed")
	}
	hash := s.hash()
	e := m.entries[key]
	if e == nil || e.hash != hash {
		loaded, err := m.load(ctx, key, hash)
		if err != nil {
			return Snapshot{}, err
		}
		if e != nil && e.cancel != nil {
			e.cancel()
		}
		e = loaded
		m.entries[key] = e
	}
	due := e.attempted.IsZero() || (s.Refresh > 0 && time.Since(e.attempted) >= time.Duration(s.Refresh)*time.Second)
	if (force || due) && e.cancel == nil {
		runCtx, cancel := context.WithCancel(m.ctx)
		e.cancel = cancel
		e.attempted = time.Now()
		e.snapshot.Running = true
		m.wg.Add(1)
		go m.run(runCtx, key, e, s)
	}
	return e.snapshot, nil
}

func (m *Manager) load(ctx context.Context, key, hash string) (*entry, error) {
	e := &entry{hash: hash}
	raw, err := m.db.GetState(ctx, statePrefix+key)
	if err != nil || raw == nil {
		return e, err
	}
	var saved record
	if err := json.Unmarshal(raw, &saved); err != nil {
		return nil, fmt.Errorf("boardsource: decode cached data: %w", err)
	}
	if saved.Spec == hash {
		e.snapshot = Snapshot{Data: saved.Data, UpdatedAt: saved.UpdatedAt}
		e.attempted, _ = time.Parse(time.RFC3339, saved.UpdatedAt)
	}
	return e, nil
}

func (m *Manager) run(ctx context.Context, key string, e *entry, s Spec) {
	defer m.wg.Done()
	var data json.RawMessage
	var err error
	select {
	case m.slots <- struct{}{}:
		data, err = m.execute(ctx, s)
		<-m.slots
	case <-ctx.Done():
		err = ctx.Err()
	}
	updatedAt := time.Now().UTC().Format(time.RFC3339Nano)
	m.mu.Lock()
	defer m.mu.Unlock()
	defer e.cancel()
	if m.entries[key] != e || ctx.Err() != nil {
		return
	}
	if err == nil {
		value, _ := json.Marshal(record{Spec: e.hash, Data: data, UpdatedAt: updatedAt})
		if saveErr := m.db.PutStates(context.WithoutCancel(ctx), map[string]json.RawMessage{statePrefix + key: value}); saveErr != nil {
			err = fmt.Errorf("save data: %w", saveErr)
		}
	}

	e.cancel = nil
	e.snapshot.Running = false
	if err != nil {
		e.snapshot.Error = err.Error()
	} else {
		e.snapshot = Snapshot{Data: data, UpdatedAt: updatedAt}
	}
}

// Forget removes the inline data belonging to a replaced board. A worker
// finishing after cancellation can no longer commit a result for the old view.
func (m *Manager) Forget(ctx context.Context, prefix string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, e := range m.entries {
		if strings.HasPrefix(key, prefix) {
			if e.cancel != nil {
				e.cancel()
			}
			delete(m.entries, key)
		}
	}
	_, err := m.db.DeleteStatePrefix(ctx, statePrefix+prefix)
	return err
}

// execute runs the source in its own process group. Stderr is discarded so
// that errors never carry what the source printed.
func (m *Manager) execute(ctx context.Context, s Spec) (json.RawMessage, error) {
	timeout := s.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	argv := s.Command
	if s.Python != "" {
		if m.python == "" {
			return nil, errors.New("no Python interpreter configured")
		}
		argv = []string{m.python, "-c", s.Python}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = s.Dir
	cmd.Env = append(kernel.WorkerEnvironment(), m.Env...)
	stdout := &limitedBuffer{}
	cmd.Stdout = stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start source: %w", err)
	}
	err := cmd.Wait()
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("source timed out after %d seconds", timeout)
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case stdout.overflow:
		return nil, fmt.Errorf("source output exceeds %d bytes", MaxOutput)
	case err != nil:
		return nil, fmt.Errorf("source failed: %w", err)
	}
	var data bytes.Buffer
	if json.Compact(&data, stdout.data) != nil {
		return nil, errors.New("source output is not valid JSON")
	}
	return data.Bytes(), nil
}

// limitedBuffer keeps draining past the limit so the source is not blocked on
// a full pipe until its timeout.
type limitedBuffer struct {
	data     []byte
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.overflow || len(b.data)+len(p) > MaxOutput {
		b.overflow = true
	} else {
		b.data = append(b.data, p...)
	}
	return len(p), nil
}
