// Package service owns one agent home and exposes private local process controls.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

var ErrOwned = errors.New("agent home already has an owner")

// Status contains diagnostics only. Never put credentials or conversation data here.
type Status struct {
	PID       int       `json:"pid"`
	Mode      string    `json:"mode,omitempty"`
	State     string    `json:"state"`
	Intent    string    `json:"intent"`
	Running   bool      `json:"running"`
	UpdatedAt time.Time `json:"updatedAt"`
	Details   any       `json:"details,omitempty"`
}

type Controls struct {
	Stop    func()
	Restart func()
	// Status provides current safe runtime diagnostics, not persisted readiness.
	Status func(context.Context) (any, error)
	// API, when set, serves /v1/ on the same owner socket. It must authenticate
	// the peer itself; ConnContext may attach per-connection peer facts.
	API         http.Handler
	ConnContext func(context.Context, net.Conn) context.Context
}

type Owner struct {
	mu     sync.Mutex
	dir    string
	lock   *os.File
	server *http.Server
	status Status
	closed bool
	done   chan struct{}
}

func directory(home string) string { return filepath.Join(home, "service") }

// DefaultHome is $STEAD_HOME, else ~/.stead/agents/default.
func DefaultHome() string {
	if home := os.Getenv("STEAD_HOME"); home != "" {
		return home
	}
	return filepath.Join(os.Getenv("HOME"), ".stead", "agents", "default")
}

// HostedRoot returns the root when home is <root>/agents/<id> of a root with
// host.json; such a home has no socket of its own, its host listens for the root.
func HostedRoot(home string) (string, bool) {
	agents := filepath.Dir(home)
	root := filepath.Dir(agents)
	if filepath.Base(agents) != "agents" {
		return "", false
	}
	_, err := os.Stat(filepath.Join(root, "host.json"))
	return root, err == nil
}

// SocketPath uses a short, private, deterministic location, independent of home
// length. Canonicalization makes symlink aliases of one home use one endpoint.
func SocketPath(home string) (string, error) {
	absolute, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	base := filepath.Join("/tmp", fmt.Sprintf("stead-%d", os.Getuid()))
	if err := privateDirectory(base); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(canonical))
	dir := filepath.Join(base, fmt.Sprintf("%x", digest))
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, "control.sock"), nil
}

func privateDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || !ok || stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("unsafe service socket directory %s: require owned non-symlink directory mode 0700", path)
	}
	return nil
}

// Acquire takes an advisory process lock. Keep it until all home users have stopped.
// The stable lock file must never be deleted: doing so would allow two owners.
func Acquire(home string) (*Owner, error) {
	dir := directory(home)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "owner.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrOwned
		}
		return nil, err
	}
	owner := &Owner{dir: dir, lock: file, done: make(chan struct{}), status: Status{PID: os.Getpid(), State: "starting", Intent: "running", Running: true}}
	// Preserve stopped intent even when startup exits before writing readiness.
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err == nil {
		var previous Status
		if err = json.Unmarshal(data, &previous); err == nil {
			if previous.Intent == "stopped" || previous.Intent == "running" {
				owner.status.Intent = previous.Intent
			} else {
				err = errors.New("invalid persisted service intent")
			}
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		file.Close()
		return nil, err
	}
	return owner, nil
}

// CurrentStatus returns the last written status snapshot.
func (o *Owner) CurrentStatus() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.status
}

// WriteStatus persists a snapshot atomically. PID, liveness and timestamp are host-owned.
func (o *Owner) WriteStatus(status Status) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.writeStatus(status)
}

func (o *Owner) writeStatus(status Status) error {
	if o.closed {
		return errors.New("service owner is closed")
	}
	if status.Intent == "" {
		status.Intent = o.status.Intent
	}
	if status.Intent != "running" && status.Intent != "stopped" {
		return fmt.Errorf("invalid service intent %q", status.Intent)
	}
	status.PID = os.Getpid()
	status.Running = true
	status.UpdatedAt = time.Now().UTC()
	if err := saveStatus(o.dir, status); err != nil {
		return err
	}
	o.status = status
	return nil
}

func saveStatus(dir string, status Status) error {
	status.Details = nil
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".status-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, "status.json"))
}

// ReadStatus is a fallback for an unavailable control endpoint. Running indicates
// ownership, not readiness. A stale PID is never used to signal a process.
func ReadStatus(home string) (Status, error) {
	dir := directory(home)
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return Status{}, err
	}
	var status Status
	if err = json.Unmarshal(data, &status); err != nil {
		return Status{}, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "owner.lock"), os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Status{}, err
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		status.Running = false
		if status.State != "stopped" {
			status.State = "not-running"
		}
	case errors.Is(err, syscall.EWOULDBLOCK):
		status.Running = true
	default:
		return Status{}, err
	}
	return status, nil
}

// StartControl starts a Unix-domain HTTP server inside a 0700 directory. The
// socket is 0600; callers must be the same trusted host user. Callbacks must only
// signal cancellation/restart, not call Owner.Close while holding other locks.
func (o *Owner) StartControl(ctx context.Context, controls Controls) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return errors.New("service owner is closed")
	}
	if o.server != nil {
		return errors.New("service control already started")
	}
	socket, err := SocketPath(filepath.Dir(o.dir))
	if err != nil {
		return err
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("refusing symlink at service socket")
		}
		if err := os.Remove(socket); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return fmt.Errorf("listen for local service controls (Unix socket path must fit the host limit): %w", err)
	}
	if err = os.Chmod(socket, 0600); err != nil {
		listener.Close()
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		status := o.status
		o.mu.Unlock()
		if controls.Status != nil {
			details, err := controls.Status(r.Context())
			if err != nil {
				http.Error(w, "runtime diagnostics unavailable", http.StatusServiceUnavailable)
				return
			}
			status.Details = details
		}
		writeResponse(w, status)
	})
	for _, action := range []string{"stop", "restart"} {
		mux.HandleFunc("POST /"+action, func(w http.ResponseWriter, r *http.Request) {
			callback := controls.Stop
			if action == "restart" {
				callback = controls.Restart
			}
			if callback == nil {
				http.Error(w, "control unavailable", http.StatusNotImplemented)
				return
			}
			o.mu.Lock()
			status := o.status
			if o.closed || (action == "restart" && (status.Intent != "running" || !status.Running)) {
				o.mu.Unlock()
				http.Error(w, "service is stopped or stopping; use explicit start", http.StatusConflict)
				return
			}
			if action == "stop" {
				status.Intent = "stopped"
				status.State = "stopping"
			} else {
				status.Intent = "running"
				status.State = "restarting"
			}
			err := o.writeStatus(status)
			status = o.status
			o.mu.Unlock()
			if err != nil {
				http.Error(w, "cannot persist service intent", http.StatusInternalServerError)
				return
			}
			writeResponse(w, status)
			// Flush acknowledgement before cancellation shuts down this server.
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			go callback()
		})
	}
	if controls.API != nil {
		mux.Handle("/v1/", controls.API)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ConnContext: controls.ConnContext}
	o.server = server
	go server.Serve(listener)
	go func() {
		select {
		case <-ctx.Done():
			server.Close()
		case <-o.done:
		}
	}()
	return nil
}

func writeResponse(w http.ResponseWriter, status Status) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

// Request never trusts a persisted PID. It talks only to the home owner's socket.
func Request(ctx context.Context, home, action string) (Status, error) {
	method := http.MethodPost
	switch action {
	case "status":
		method = http.MethodGet
	case "stop", "restart":
	default:
		return Status{}, fmt.Errorf("unknown service action %q", action)
	}
	socket, err := SocketPath(home)
	if err != nil {
		return Status{}, err
	}
	info, err := os.Lstat(socket)
	if err != nil {
		return Status{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Status{}, errors.New("refusing symlink at service socket")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, method, "http://localhost/"+action, nil)
	if err != nil {
		return Status{}, err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return Status{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Status{}, fmt.Errorf("service %s returned HTTP %d", action, response.StatusCode)
	}
	var status Status
	if err = json.NewDecoder(response.Body).Decode(&status); err != nil {
		return Status{}, err
	}
	return status, nil
}

// Close shuts down controls, records shutdown, then releases ownership. It leaves
// the intent unchanged, so an intentional stop remains stopped after restart.
func (o *Owner) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil
	}
	var result error
	if o.server != nil {
		result = o.server.Close()
	}
	status := o.status
	status.State = "stopped"
	status.Running = false
	status.UpdatedAt = time.Now().UTC()
	if err := saveStatus(o.dir, status); err != nil {
		result = errors.Join(result, err)
	}
	o.closed = true
	close(o.done)
	if err := syscall.Flock(int(o.lock.Fd()), syscall.LOCK_UN); err != nil {
		result = errors.Join(result, err)
	}
	return errors.Join(result, o.lock.Close())
}
