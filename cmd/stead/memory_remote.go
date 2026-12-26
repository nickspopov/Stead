package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/memory"
)

const memoryRemoteUsage = `Usage: stead memory remote COMMAND --home /absolute/agent/home
  status                              Show the local revision and last attempt
  set --repo OWNER/NAME --confirm-history SHA
                                      Back up all main history to private GitHub
  off                                 Stop future pushes; remote data remains`

const remoteFile = "memory-remote.json"

type memoryDestination struct {
	Home   string `json:"home"`
	Repo   string `json:"repo"`
	ID     int64  `json:"id"`
	Anchor string `json:"anchor"`
}

type pushReport struct {
	Destination memoryDestination `json:"destination"`
	At          time.Time         `json:"at"`
	Revision    string            `json:"revision"`
	Failure     string            `json:"failure,omitempty"`
}

func memoryRemoteCommand(ctx context.Context, args []string, out, diagnostic io.Writer, lookup func(context.Context, string) (int64, error)) error {
	if len(args) == 0 {
		return errors.New(memoryRemoteUsage)
	}
	action := args[0]
	if action == "--help" || action == "-h" {
		fmt.Fprintln(diagnostic, memoryRemoteUsage)
		return nil
	}
	fs := flag.NewFlagSet("memory remote", flag.ContinueOnError)
	fs.SetOutput(diagnostic)
	home := fs.String("home", "", "absolute path to an agent home")
	var repo, anchor string
	switch action {
	case "set":
		fs.StringVar(&repo, "repo", "", "private GitHub repository: OWNER/NAME")
		fs.StringVar(&anchor, "confirm-history", "", "current full main SHA; confirms sending all history and future commits")
	case "off", "status":
	default:
		return errors.New(memoryRemoteUsage)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return helpOK(err)
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*home) {
		return errors.New(memoryRemoteUsage)
	}
	dir, err := filepath.EvalSymlinks(*home)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, remoteFile)
	if action != "status" {
		// Serialize setup through publication. In particular, off must not return
		// while an earlier set is still waiting for repository verification.
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			return err
		}
		if action == "set" {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return errors.New("cannot set a backup over an existing configuration; check status first")
			}
		}
	}
	if action == "off" {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			return errors.New("not a regular backup configuration file")
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Fprintln(out, "Disabled. An attempt already in progress may finish. No remote data was removed.")
		return nil
	}
	root := filepath.Join(dir, "memory")
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return errors.New("expected an existing agent memory directory")
	}
	mem, err := memory.Open(root)
	if err != nil {
		return err
	}
	rev, err := mem.Revision(ctx)
	if err != nil {
		return errors.New("cannot read memory main")
	}
	fmt.Fprintln(out, "Local main:", rev)
	if action == "status" {
		dest, err := readDestination(dir)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(out, "Backup disabled.")
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Configured: github.com/%s (ID %d)\n", dest.Repo, dest.ID)
		data, err := readRemoteFile(path + ".status")
		var report pushReport
		if err != nil || json.Unmarshal(data, &report) != nil || report.Destination != dest || report.At.IsZero() || !validRemoteSHA(report.Revision) {
			fmt.Fprintln(out, "No matching backup report yet.")
			return nil
		}
		fmt.Fprintf(out, "Last attempt: %s %s\n", report.At.Format(time.RFC3339), report.Revision)
		if report.Failure != "" {
			fmt.Fprintln(out, "Not confirmed:", safePushFailure(report.Failure))
		} else {
			fmt.Fprintln(out, "Push confirmed at that time.")
		}
		return nil
	}
	if !memory.ValidGitHubRepo(repo) || anchor != rev {
		return errors.New("set requires --repo OWNER/NAME and --confirm-history with the current full SHA; this sends the entire main history, including deleted files, and future commits")
	}
	id, err := lookup(ctx, repo)
	if err != nil {
		return err
	}
	if id <= 0 {
		return errors.New("private repository not verified")
	}
	if now, err := mem.Revision(ctx); err != nil || now != anchor {
		return errors.New("memory changed during verification; check status and confirm again")
	}
	if err := saveRemoteFile(path, memoryDestination{dir, repo, id, anchor}, true); err != nil {
		return err
	}
	fmt.Fprintf(out, "Configured for github.com/%s. A running daemon picks this up within 30 seconds; check status for confirmation.\n", repo)
	return nil
}

func saveRemoteFile(path string, v any, exclusive bool) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".remote-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if exclusive {
		if err = os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
			return errors.New("a backup is already configured; turn it off first")
		}
		return err
	}
	return os.Rename(f.Name(), path)
}

func readDestination(dir string) (memoryDestination, error) {
	var d memoryDestination
	raw, err := readRemoteFile(filepath.Join(dir, remoteFile))
	if err != nil {
		return d, err
	}
	if json.Unmarshal(raw, &d) != nil || d.Home != dir || d.ID <= 0 || !memory.ValidGitHubRepo(d.Repo) || !validRemoteSHA(d.Anchor) {
		return memoryDestination{}, errors.New("invalid or relocated memory remote configuration")
	}
	encoded, _ := json.Marshal(d)
	if string(encoded) != string(raw) {
		return memoryDestination{}, errors.New("unexpected memory remote format")
	}
	return d, nil
}

// A configuration change replaces the worker, not the profile or its writers.
func watchMemoryRemote(ctx context.Context, home string, mem *memory.Memory, push pushMemory, interval time.Duration) {
	dir, err := filepath.EvalSymlinks(home)
	if err != nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var active memoryDestination
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	for {
		dest, err := readDestination(dir)
		if err != nil {
			dest = memoryDestination{}
		}
		if dest != active {
			if stop != nil {
				stop()
				stop = nil
			}
			active = dest
			if dest.ID != 0 {
				worker, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				stop = func() { cancel(); <-done }
				go func() {
					defer close(done)
					dest.run(worker, mem, push)
				}()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type pushMemory func(context.Context, string, int64, string) error

func (dest memoryDestination) run(worker context.Context, mem *memory.Memory, push pushMemory) {
	dir := dest.Home
	mem.RunPushLoop(worker, func(parent context.Context, rev string) error {
		attempt, cancel := context.WithTimeout(parent, 3*time.Minute)
		defer cancel()
		current, err := readDestination(dir)
		if err != nil || current != dest {
			return errors.New("backup configuration changed")
		}
		if !mem.DescendsFrom(attempt, rev, dest.Anchor) {
			err = errors.New("memory no longer descends from the confirmed revision")
		} else {
			err = push(attempt, dest.Repo, dest.ID, rev)
		}
		report := pushReport{Destination: dest, At: time.Now().UTC(), Revision: rev}
		if err != nil {
			report.Failure = err.Error()
		}
		if saveRemoteFile(filepath.Join(dir, remoteFile+".status"), report, false) != nil {
			fmt.Fprintln(os.Stderr, "Could not record memory backup status.")
		}
		return err
	})
}

func readRemoteFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return nil, errors.New("unsafe memory remote file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func validRemoteSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func safePushFailure(s string) string {
	for _, err := range []error{memory.ErrGitHubCLINotFound, memory.ErrGitHubLookupFailed, memory.ErrGitHubRepoMismatch, memory.ErrGitHubRepoIDMismatch, memory.ErrGitHubRepoNotPrivate, memory.ErrGitHubRepoArchived, memory.ErrGitHubRepoDisabled, memory.ErrGitHubNoPushPermission, memory.ErrGitHubPushRejected, memory.ErrGitHubTimedOut} {
		if s == err.Error() {
			return s
		}
	}
	return "check the local history, network, repository and GitHub CLI login"
}
