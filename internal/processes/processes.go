// Package processes owns trusted-host shell executions and their durable receipts.
package processes

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const MaxYield = 300 * time.Second

// stopMargin is how long a stop may take beyond its grace.
const stopMargin = time.Second + 2*listTimeout
const defaultMemory = 1024 * 1024
const defaultDisk = 16 * 1024 * 1024

var ErrNotFound = errors.New("processes: process not found for owner")

type Config struct {
	Root              string
	Notify            func(context.Context, Event) error
	MonitorExecutable string
	// MaxMemoryBytes bounds returned output; MaxDiskBytes bounds total captured
	// stdout, stderr and combined bytes per execution. Excess output is discarded.
	MaxMemoryBytes, MaxDiskBytes int64
}
type Options struct {
	// Generation is an opaque owner continuation epoch, not monitor liveness.
	Generation int64             `json:"generation"`
	Cwd        string            `json:"cwd,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Persistent bool              `json:"persistent,omitempty"`
	// Destination is the transport destination of the run that started the
	// process ("" keeps its completion local); nil when no run decided it.
	Destination *string `json:"-"`
	// OriginRequestID is tasks.RunOrigin of the run that started the process.
	OriginRequestID string `json:"-"`
}
type Handle struct {
	Generation int64      `json:"generation"`
	ID         string     `json:"id"`
	OwnerID    string     `json:"owner_id"`
	Command    string     `json:"command"`
	PID        int        `json:"pid"`
	Status     string     `json:"status"`
	Running    bool       `json:"running"`
	ExitCode   *int       `json:"exit_code"`
	Error      string     `json:"error,omitempty"`
	Persistent bool       `json:"persistent"`
	Cwd        string     `json:"cwd"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}
type Output struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Combined  string `json:"combined"`
	Truncated bool   `json:"truncated"`
}
type Event struct {
	ID      string `json:"id"`
	OwnerID string `json:"owner_id"`
	Handle  Handle `json:"handle"`
	// Destination and OriginRequestID are those of Options at the start.
	Destination     *string `json:"-"`
	OriginRequestID string  `json:"-"`
}
type Service struct {
	cfg       Config
	db        *sql.DB
	lock      *os.File
	mu        sync.Mutex
	closed    bool
	active    map[string]chan struct{}
	launching map[string]bool
	cancel    context.CancelFunc
	done      chan struct{}
}

func Open(cfg Config) (*Service, error) {
	if cfg.Root == "" {
		return nil, errors.New("processes: Root required")
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	cfg.Root = root
	if cfg.MaxMemoryBytes == 0 {
		cfg.MaxMemoryBytes = defaultMemory
	}
	if cfg.MaxDiskBytes == 0 {
		cfg.MaxDiskBytes = defaultDisk
	}
	if cfg.MaxMemoryBytes < 3 || cfg.MaxDiskBytes < 2 {
		return nil, errors.New("processes: output limits too small")
	}
	if cfg.MonitorExecutable == "" {
		cfg.MonitorExecutable, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	lock, err := lockFile(filepath.Join(root, "service.lock"))
	if err != nil {
		return nil, fmt.Errorf("processes: another service owns root: %w", err)
	}
	db, err := openDB(root)
	if err != nil {
		lock.Close()
		return nil, err
	}
	s := &Service{cfg: cfg, db: db, lock: lock, active: make(map[string]chan struct{}), launching: make(map[string]bool), done: make(chan struct{})}
	if err = s.recover(); err != nil {
		db.Close()
		lock.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.events(ctx)
	return s, nil
}
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func openDB(root string) (*sql.DB, error) {
	path := filepath.Join(root, "processes.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	err = errors.Join(f.Chmod(0600), f.Close())
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS executions(id TEXT PRIMARY KEY,owner TEXT NOT NULL,command TEXT NOT NULL,cwd TEXT NOT NULL,env TEXT NOT NULL,persistent INTEGER NOT NULL,status TEXT NOT NULL,pid INTEGER NOT NULL DEFAULT 0,exit_code INTEGER,error TEXT NOT NULL DEFAULT '',created_ns INTEGER NOT NULL,finished_ns INTEGER,memory_limit INTEGER NOT NULL,disk_limit INTEGER NOT NULL,kill_grace_ns INTEGER,notified INTEGER NOT NULL DEFAULT 0,generation INTEGER NOT NULL DEFAULT 0,destination TEXT,origin_request_id TEXT NOT NULL DEFAULT '');
 CREATE INDEX IF NOT EXISTS executions_owner ON executions(owner,created_ns);
 CREATE INDEX IF NOT EXISTS executions_active ON executions(status) WHERE status IN ('starting','running');
 CREATE INDEX IF NOT EXISTS executions_notify ON executions(created_ns) WHERE notified=0;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	rows, err := db.Query(`PRAGMA table_info(executions)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err = rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			db.Close()
			return nil, err
		}
		columns[name] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		db.Close()
		return nil, err
	}
	for name, definition := range map[string]string{"generation": "INTEGER NOT NULL DEFAULT 0", "destination": "TEXT", "origin_request_id": "TEXT NOT NULL DEFAULT ''"} {
		if columns[name] {
			continue
		}
		if _, err = db.Exec(`ALTER TABLE executions ADD COLUMN ` + name + ` ` + definition); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

const selectHandle = `SELECT id,owner,command,pid,status,exit_code,error,persistent,cwd,created_ns,finished_ns,generation FROM executions`

type scanner interface{ Scan(...any) error }

func scanHandle(row scanner) (Handle, error) {
	var h Handle
	var exit, finish sql.NullInt64
	var created int64
	err := row.Scan(&h.ID, &h.OwnerID, &h.Command, &h.PID, &h.Status, &exit, &h.Error, &h.Persistent, &h.Cwd, &created, &finish, &h.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return h, ErrNotFound
	}
	if err != nil {
		return h, err
	}
	h.CreatedAt = time.Unix(0, created).UTC()
	if finish.Valid {
		v := time.Unix(0, finish.Int64).UTC()
		h.FinishedAt = &v
	}
	if exit.Valid {
		v := int(exit.Int64)
		h.ExitCode = &v
	}
	h.Running = h.Status == "starting" || h.Status == "running"
	return h, nil
}
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// Start admits exactly once. ctx cancellation after admission does not terminate
// a background process; use Kill. The shell is /bin/bash -c, never a login shell.
func (s *Service) Start(ctx context.Context, owner, command string, opts Options) (Handle, error) {
	if owner == "" || strings.TrimSpace(command) == "" {
		return Handle{}, errors.New("processes: owner and command required")
	}
	if err := ctx.Err(); err != nil {
		return Handle{}, err
	}
	cwd := opts.Cwd
	var err error
	if cwd == "" {
		cwd, err = os.Getwd()
	} else {
		cwd, err = filepath.Abs(cwd)
	}
	if err != nil {
		return Handle{}, err
	}
	st, err := os.Stat(cwd)
	if err != nil {
		return Handle{}, err
	}
	if !st.IsDir() {
		return Handle{}, errors.New("processes: cwd is not a directory")
	}
	env, err := environment(opts.Env)
	if err != nil {
		return Handle{}, err
	}
	raw, _ := json.Marshal(env)
	id := newID()
	dir := filepath.Join(s.cfg.Root, id)
	if err = os.Mkdir(dir, 0700); err != nil {
		return Handle{}, err
	}
	s.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.mu.Unlock()
		}
	}()
	if s.closed {
		return Handle{}, errors.New("processes: service closed")
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO executions(id,owner,command,cwd,env,persistent,status,created_ns,memory_limit,disk_limit,generation,destination,origin_request_id) VALUES(?,?,?,?,?,?,'starting',?,?,?,?,?,?)`, id, owner, command, cwd, string(raw), opts.Persistent, time.Now().UnixNano(), s.cfg.MaxMemoryBytes, s.cfg.MaxDiskBytes, opts.Generation, opts.Destination, opts.OriginRequestID)
	if err != nil {
		return Handle{}, err
	}
	monitor := exec.Command(s.cfg.MonitorExecutable, "process-monitor", s.cfg.Root, id)
	monitor.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	monitor.Env, _ = environment(nil)
	var readLife, writeLife *os.File
	if !opts.Persistent {
		readLife, writeLife, err = os.Pipe()
		if err != nil {
			_ = s.finish(id, "failed", nil, err.Error())
			return Handle{}, err
		}
		monitor.ExtraFiles = []*os.File{readLife}
	}
	s.launching[id] = true
	err = monitor.Start()
	if readLife != nil {
		_ = readLife.Close()
	}
	if err != nil {
		delete(s.launching, id)
		if writeLife != nil {
			_ = writeLife.Close()
		}
		_ = s.finish(id, "failed", nil, err.Error())
	} else {
		done := make(chan struct{})
		if !opts.Persistent {
			s.active[id] = done
		}
		// A one-byte admission handshake prevents a monitor from starting the
		// command if the daemon dies before handing off its liveness pipe.
		if writeLife != nil {
			_, _ = writeLife.Write([]byte{1})
		}
		go func() {
			waitErr := monitor.Wait()
			if writeLife != nil {
				_ = writeLife.Close()
			}
			s.mu.Lock()
			if !s.closed {
				var current string
				_ = s.db.QueryRow(`SELECT status FROM executions WHERE id=?`, id).Scan(&current)
				status := "interrupted"
				message := "monitor exited without a terminal receipt"
				if current == "starting" {
					status = "failed"
					message = fmt.Sprintf("monitor %q exited before shell startup; MonitorExecutable must dispatch process-monitor ROOT ID to processes.RunMonitor before normal application startup", s.cfg.MonitorExecutable)
				}
				if waitErr != nil {
					message += ": " + waitErr.Error()
				}
				_ = s.finish(id, status, nil, message)
			}
			delete(s.launching, id)
			delete(s.active, id)
			s.mu.Unlock()
			close(done)
		}()
		s.mu.Unlock()
		locked = false
		defer func() { s.mu.Lock(); delete(s.launching, id); s.mu.Unlock() }()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			handle, pollErr := s.Poll(ctx, owner, id)
			if pollErr != nil {
				err = pollErr
				break
			}
			if handle.Status != "starting" {
				break
			}
			select {
			case <-done:
				break
			default:
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err != nil {
		return Handle{}, err
	}
	if locked {
		s.mu.Unlock()
		locked = false
	}
	return s.Poll(ctx, owner, id)
}

// Only these non-secret host settings are inherited. Explicit caller overrides
// are trusted and may set any valid environment key, including PATH.
func environment(overrides map[string]string) ([]string, error) {
	keys := []string{"PATH", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL", "TZ"}
	env := make(map[string]string)
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	if env["PATH"] == "" {
		env["PATH"] = "/usr/bin:/bin:/usr/sbin:/sbin"
	}
	for k, v := range overrides {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return nil, errors.New("processes: invalid environment entry")
		}
		env[k] = v
	}
	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result, nil
}
func (s *Service) Poll(ctx context.Context, owner, id string) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Handle{}, errors.New("processes: service closed")
	}
	return scanHandle(s.db.QueryRowContext(ctx, selectHandle+` WHERE owner=? AND id=?`, owner, id))
}

// Observe acknowledges a terminal receipt consumed by the owning cell. It
// suppresses future completion delivery; the engine also gates callbacks until
// the active cell/turn finishes, since a callback may already be in flight.
// Running receipts are not acknowledged. Poll itself remains a pure read.
func (s *Service) Observe(ctx context.Context, owner, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("processes: service closed")
	}
	var status string
	if err := s.db.QueryRowContext(ctx, `SELECT status FROM executions WHERE owner=? AND id=?`, owner, id).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if status == "starting" || status == "running" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE executions SET notified=1 WHERE owner=? AND id=? AND status NOT IN ('starting','running')`, owner, id)
	return err
}

// IsObserved reports whether completion is already acknowledged, either by an
// owning-cell observation or by successful completion delivery.
func (s *Service) IsObserved(ctx context.Context, owner, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, errors.New("processes: service closed")
	}
	var acknowledged bool
	err := s.db.QueryRowContext(ctx, `SELECT notified FROM executions WHERE owner=? AND id=?`, owner, id).Scan(&acknowledged)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return acknowledged, err
}

func (s *Service) Await(ctx context.Context, owner, id string, yield time.Duration) (Handle, error) {
	if yield < 0 || yield > MaxYield {
		return Handle{}, errors.New("processes: yield must be between zero and 300 seconds")
	}
	h, err := s.Poll(ctx, owner, id)
	if err != nil || !h.Running || yield == 0 {
		return h, err
	}
	timer := time.NewTimer(yield)
	defer timer.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return h, ctx.Err()
		case <-timer.C:
			return s.Poll(ctx, owner, id)
		case <-tick.C:
			h, err = s.Poll(ctx, owner, id)
			if err != nil || !h.Running {
				return h, err
			}
		}
	}
}
func (s *Service) List(ctx context.Context, owner string) ([]Handle, error) {
	return s.listHandles(ctx, ` WHERE owner=? ORDER BY created_ns,id`, owner)
}

func (s *Service) listHandles(ctx context.Context, suffix string, arg any) ([]Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("processes: service closed")
	}
	rows, err := s.db.QueryContext(ctx, selectHandle+suffix, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Handle{}
	for rows.Next() {
		h, err := scanHandle(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, h)
	}
	return result, rows.Err()
}

// Unsettled reports work of owner that will still wake it: a running ordinary
// (non-persistent) process, or a finished process of the current generation
// whose completion notice is not delivered yet. Persistent processes may run
// indefinitely and count only once finished.
func (s *Service) Unsettled(ctx context.Context, owner string, generation int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, errors.New("processes: service closed")
	}
	var unsettled bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM executions WHERE owner=? AND ((persistent=0 AND status IN ('starting','running')) OR (status NOT IN ('starting','running','cancelled') AND notified=0 AND generation=?)))`, owner, generation).Scan(&unsettled)
	return unsettled, err
}

// Version changes whenever the database commits a change. The service uses
// one connection, so total_changes() counts its own writes and data_version
// counts commits by other connections or processes. Equal versions around a
// series of reads mean no commit happened in between.
func (s *Service) Version(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var changes, version int64
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&changes); err != nil {
		return "", err
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d", changes, version), nil
}

// ListRunning lists the running executions of every owner, newest first, at
// most limit rows.
func (s *Service) ListRunning(ctx context.Context, limit int) ([]Handle, error) {
	return s.listHandles(ctx, ` WHERE status IN ('starting','running') ORDER BY created_ns DESC,id LIMIT ?`, limit)
}

func (s *Service) Kill(ctx context.Context, owner, id string, grace time.Duration) (Handle, error) {
	if grace < 0 {
		return Handle{}, errors.New("processes: negative kill grace")
	}
	h, err := s.Poll(ctx, owner, id)
	if err != nil || !h.Running {
		return h, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Handle{}, errors.New("processes: service closed")
	}
	_, err = s.db.ExecContext(ctx, `UPDATE executions SET kill_grace_ns=COALESCE(kill_grace_ns,?) WHERE owner=? AND id=? AND status IN ('starting','running')`, int64(grace), owner, id)
	s.mu.Unlock()
	if err != nil {
		return Handle{}, err
	}
	// Grace can exceed a single user await; the actual cancellation continues.
	wait := grace + stopMargin
	if wait > MaxYield {
		wait = MaxYield
	}
	return s.Await(ctx, owner, id, wait)
}

// CancelOwner is for explicit conversation Stop, not normal turn completion.
// Persistent jobs require their own explicit Kill and survive conversation Stop.
func (s *Service) CancelOwner(ctx context.Context, owner string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("processes: service closed")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE executions SET kill_grace_ns=COALESCE(kill_grace_ns,?) WHERE owner=? AND persistent=0 AND status IN ('starting','running')`, int64(250*time.Millisecond), owner)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	handles, err := s.List(ctx, owner)
	if err != nil {
		return err
	}
	for _, h := range handles {
		if h.Persistent || !h.Running {
			continue
		}
		h, err = s.Await(ctx, owner, h.ID, stopMargin)
		if err != nil {
			return err
		}
		if h.Running {
			return errors.New("processes: cancellation is still running")
		}
	}
	return nil
}

func (s *Service) Output(ctx context.Context, owner, id string) (Output, error) {
	if _, err := s.Poll(ctx, owner, id); err != nil {
		return Output{}, err
	}
	var out Output
	limit := s.cfg.MaxMemoryBytes / 3
	for _, item := range []struct {
		name   string
		target *string
	}{{"stdout", &out.Stdout}, {"stderr", &out.Stderr}, {"combined", &out.Combined}} {
		text, truncated, err := readSuffix(filepath.Join(s.cfg.Root, id, item.name), limit)
		if err != nil {
			return out, err
		}
		*item.target = text
		out.Truncated = out.Truncated || truncated
	}
	if _, err := os.Stat(filepath.Join(s.cfg.Root, id, "truncated")); err == nil {
		out.Truncated = true
	}
	return out, nil
}
func (s *Service) Tail(ctx context.Context, owner, id string, lines int) (string, error) {
	if lines < 0 {
		return "", errors.New("processes: negative line count")
	}
	if _, err := s.Poll(ctx, owner, id); err != nil {
		return "", err
	}
	if lines == 0 {
		return "", nil
	}
	text, _, err := readSuffix(filepath.Join(s.cfg.Root, id, "combined"), s.cfg.MaxMemoryBytes)
	if err != nil {
		return "", err
	}
	end := len(text)
	if end > 0 && text[end-1] == '\n' {
		end--
	}
	for i := end - 1; i >= 0; i-- {
		if text[i] == '\n' {
			lines--
			if lines == 0 {
				return text[i+1:], nil
			}
		}
	}
	return text, nil
}
func readSuffix(path string, limit int64) (string, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	start := st.Size() - limit
	if start < 0 {
		start = 0
	}
	if _, err = f.Seek(start, io.SeekStart); err != nil {
		return "", false, err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	return string(data), start > 0, err
}
func (s *Service) finish(id, status string, exit *int, message string) error {
	return finish(s.db, id, status, exit, message)
}
func finish(db *sql.DB, id, status string, exit *int, message string) error {
	_, err := db.Exec(`UPDATE executions SET status=?,exit_code=?,error=?,finished_ns=? WHERE id=? AND status IN ('starting','running')`, status, exit, message, time.Now().UnixNano(), id)
	return err
}
func (s *Service) recover() error {
	rows, err := s.db.Query(selectHandle + ` WHERE status IN ('starting','running')`)
	if err != nil {
		return err
	}
	var handles []Handle
	for rows.Next() {
		h, e := scanHandle(rows)
		if e != nil {
			rows.Close()
			return e
		}
		handles = append(handles, h)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, h := range handles {
		s.mu.Lock()
		_, local := s.active[h.ID]
		local = local || s.launching[h.ID]
		s.mu.Unlock()
		if local {
			continue
		}
		lock, e := lockFile(filepath.Join(s.cfg.Root, h.ID, "monitor.lock"))
		if e != nil {
			if errors.Is(e, syscall.EWOULDBLOCK) || errors.Is(e, syscall.EAGAIN) {
				continue
			}
			return e
		}
		lock.Close()
		if err = s.finish(h.ID, "interrupted", nil, "execution interrupted; effects may have occurred; not replayed"); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) events(ctx context.Context) {
	defer close(s.done)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		_ = s.recover()
		if s.cfg.Notify == nil {
			continue
		}
		rows, err := s.db.QueryContext(ctx, selectHandle+` WHERE status NOT IN ('starting','running') AND notified=0 ORDER BY created_ns`)
		if err != nil {
			continue
		}
		var hs []Handle
		for rows.Next() {
			h, e := scanHandle(rows)
			if e == nil {
				hs = append(hs, h)
			}
		}
		rows.Close()
		for _, h := range hs {
			if ctx.Err() != nil {
				return
			}
			var destination sql.NullString
			event := Event{ID: h.ID + ":completed", OwnerID: h.OwnerID, Handle: h}
			if err = s.db.QueryRowContext(ctx, `SELECT destination,origin_request_id FROM executions WHERE id=?`, h.ID).Scan(&destination, &event.OriginRequestID); err != nil {
				continue
			}
			if destination.Valid {
				event.Destination = &destination.String
			}
			if err = s.cfg.Notify(ctx, event); err == nil {
				_, _ = s.db.ExecContext(ctx, `UPDATE executions SET notified=1 WHERE id=?`, h.ID)
			}
		}
	}
}

// Close cancels and reaps ordinary children. Explicit persistent monitors remain
// alive, and their receipts/notifications are collected by the next Open.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancel()
	var waits []chan struct{}
	for id, done := range s.active {
		waits = append(waits, done)
		_, _ = s.db.Exec(`UPDATE executions SET kill_grace_ns=COALESCE(kill_grace_ns,?) WHERE id=? AND status IN ('starting','running')`, int64(250*time.Millisecond), id)
	}
	s.mu.Unlock()
	for _, done := range waits {
		<-done
	}
	<-s.done
	return errors.Join(s.db.Close(), s.lock.Close())
}

// RunMonitor is the hidden same-binary process-monitor ROOT ID entrypoint. Call
// it before opening the daemon's service/storage locks. It never replays a job.
func RunMonitor(ctx context.Context, root, id string) error {
	// ID is generated locally; reject path traversal from direct CLI invocation.
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != 16 {
		return errors.New("processes: invalid monitor ID")
	}
	db, err := openDB(root)
	if err != nil {
		return err
	}
	defer db.Close()
	var persistent bool
	if err = db.QueryRow(`SELECT persistent FROM executions WHERE id=?`, id).Scan(&persistent); err != nil {
		return err
	}
	if !persistent {
		life := os.NewFile(3, "coordinator-liveness")
		if life == nil {
			return errors.New("processes: missing coordinator liveness pipe")
		}
		defer life.Close()
		info, statErr := life.Stat()
		if statErr != nil || info.Mode()&os.ModeNamedPipe == 0 {
			_ = finish(db, id, "failed", nil, "missing coordinator liveness pipe")
			return errors.New("processes: coordinator liveness descriptor is not a pipe")
		}
		syscall.CloseOnExec(int(life.Fd()))
		var token [1]byte
		if _, err = io.ReadFull(life, token[:]); err != nil || token[0] != 1 {
			_ = finish(db, id, "cancelled", nil, "coordinator lost before monitor handoff")
			if err == nil {
				err = errors.New("processes: invalid coordinator handoff")
			}
			return err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go func() { var b [1]byte; _, _ = life.Read(b[:]); cancel() }()
	}
	return run(ctx, db, root, id)
}

// capture serializes stdout/stderr writes to preserve observed chunk ordering.
// It consumes pipes completely even after the capture budget is exhausted.
type capture struct {
	mu                 sync.Mutex
	out, err, combined *os.File
	remaining          int64
	truncated          bool
	dir                string
}
type streamWriter struct {
	capture *capture
	stderr  bool
}

func (w streamWriter) Write(p []byte) (int, error) {
	c := w.capture
	c.mu.Lock()
	defer c.mu.Unlock()
	original := len(p)
	keep := int64(original)
	if keep > c.remaining {
		keep = c.remaining
	}
	if keep < int64(original) && !c.truncated {
		c.truncated = true
		_ = os.WriteFile(filepath.Join(c.dir, "truncated"), nil, 0600)
	}
	target := c.out
	if w.stderr {
		target = c.err
	}
	_, e1 := target.Write(p[:keep])
	_, e2 := c.combined.Write(p[:keep])
	c.remaining -= keep
	return original, errors.Join(e1, e2)
}
func newCapture(dir string, disk int64) (*capture, error) {
	c := &capture{remaining: disk / 2, dir: dir}
	var err error
	c.out, err = os.OpenFile(filepath.Join(dir, "stdout"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	c.err, err = os.OpenFile(filepath.Join(dir, "stderr"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		c.out.Close()
		return nil, err
	}
	c.combined, err = os.OpenFile(filepath.Join(dir, "combined"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		c.out.Close()
		c.err.Close()
		return nil, err
	}
	return c, nil
}
func (c *capture) close() { c.out.Close(); c.err.Close(); c.combined.Close() }

func run(ctx context.Context, db *sql.DB, root, id string) (result error) {
	lock, err := lockFile(filepath.Join(root, id, "monitor.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	var command, cwd, envJSON, status string
	var disk int64
	err = db.QueryRow(`SELECT command,cwd,env,status,disk_limit FROM executions WHERE id=?`, id).Scan(&command, &cwd, &envJSON, &status, &disk)
	if err != nil {
		return err
	}
	if status != "starting" {
		return errors.New("processes: execution already admitted or interrupted")
	}
	fail := func(err error) error { _ = finish(db, id, "failed", nil, err.Error()); return err }
	var env []string
	if err = json.Unmarshal([]byte(envJSON), &env); err != nil {
		return fail(err)
	}
	capture, err := newCapture(filepath.Join(root, id), disk)
	if err != nil {
		return fail(err)
	}
	defer capture.close()
	cmd := exec.Command("/bin/bash", "-c", command)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = streamWriter{capture: capture}
	cmd.Stderr = streamWriter{capture: capture, stderr: true}
	if err = ctx.Err(); err != nil {
		return finish(db, id, "cancelled", nil, "coordinator lost before shell start")
	}
	if err = cmd.Start(); err != nil {
		return fail(err)
	}
	// Only this runner ever signals its own shell and what that started, never
	// a PID from SQLite.
	pid := cmd.Process.Pid
	_, err = db.Exec(`UPDATE executions SET status='running',pid=? WHERE id=? AND status='starting'`, pid, id)
	if err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return fail(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- observeExit(pid) }()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	drained := make(chan error, 1)
	lost := ctx.Done()
	started := tree{shell: pid}
	var killAt time.Time
	cancelled := false
	escalated := false
	signal := func(grace time.Duration) {
		if cancelled {
			return
		}
		cancelled = true
		started.terminate()
		killAt = time.Now().Add(grace)
	}
	escalate := func() {
		if cancelled && !escalated {
			time.Sleep(time.Until(killAt))
			started.kill()
			escalated = true
		}
	}
	for {
		if !time.Now().Before(killAt) {
			escalate()
		}
		select {
		case err = <-exited:
			if err != nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				_ = cmd.Wait()
				return fail(fmt.Errorf("observe child exit: %w", err))
			}
			// Do not reap the leader until the last group signal. Retaining its
			// waitable PID prevents PGID reuse even when a TERM-ignoring child
			// closes its output and the leader exits before grace expires.
			escalate()
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			// Wait frees the PID at once, then lasts until the output closes: a
			// command in another group can hold it, and a stop must still reach it.
			started.shell = 0
			go func() { drained <- cmd.Wait() }()
		case err = <-drained:
			escalate()
			code := cmd.ProcessState.ExitCode()
			status = "completed"
			message := ""
			if err != nil {
				message = err.Error()
			}
			if cancelled {
				status = "cancelled"
			}
			return finish(db, id, status, &code, message)
		case <-lost:
			lost = nil
			// Coordinator loss is not a graceful user Stop: terminate promptly
			// so a replacement daemon cannot leave old ordinary work running.
			signal(0)
		case <-ticker.C:
			var grace sql.NullInt64
			if e := db.QueryRow(`SELECT kill_grace_ns FROM executions WHERE id=?`, id).Scan(&grace); e == nil && grace.Valid {
				signal(time.Duration(grace.Int64))
			}
		}
	}
}
