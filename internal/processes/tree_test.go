package processes

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
	}
}

// readPID waits for the ID that a command writes to a file and ends that
// process with the test.
func readPID(t *testing.T, path string) (pid int) {
	t.Helper()
	eventually(t, "no process ID in "+path, func() bool {
		raw, _ := os.ReadFile(path)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid > 0 && strings.HasSuffix(string(raw), "\n")
	})
	t.Cleanup(func() {
		if alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid
}

func alive(pid int) bool {
	out, _ := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func TestStopEndsCommandsInOtherProcessGroups(t *testing.T) {
	const grace = 250 * time.Millisecond // as in CancelOwner
	kill := func(s *Service, h Handle) error {
		_, err := s.Kill(context.Background(), "owner", h.ID, grace)
		return err
	}
	stop := func(s *Service, _ Handle) error { return s.CancelOwner(context.Background(), "owner") }
	for name, end := range map[string]struct {
		stop       func(*Service, Handle) error
		persistent bool
		only       string
	}{"stop": {stop, false, ""}, "kill": {kill, false, "ignores TERM"}, "kill persistent": {kill, true, "ignores TERM"}} {
		for command, script := range map[string]string{
			"timeout":      `timeout 60 sh -c 'echo $$ > child; exec sleep 60'; echo end`,
			"nested":       `timeout 60 sh -c 'timeout 50 sh -c "echo \$\$ > child; exec sleep 60"; echo inner'; echo end`,
			"cleans up":    `timeout 60 sh -c 'trap "echo > cleaned; exit" TERM; sleep 60 > /dev/null 2>&1 & echo $$ > child; wait'; echo end`,
			"ignores TERM": `timeout 60 sh -c 'trap "" TERM; echo $$ > child; exec sleep 60'; echo end`,
		} {
			if end.only != "" && command != end.only {
				continue
			}
			t.Run(name+"/"+command, func(t *testing.T) {
				s, cwd := openTest(t, Config{}), t.TempDir()
				h := startTest(t, s, script, Options{Cwd: cwd, Persistent: end.persistent})
				child := readPID(t, filepath.Join(cwd, "child"))
				if group, err := syscall.Getpgid(child); err != nil || group == h.PID {
					t.Fatalf("the child is in the shell's group: %d %v", group, err)
				}
				began := time.Now()
				if err := end.stop(s, h); err != nil {
					t.Fatal(err)
				}
				if h = awaitTest(t, s, h); h.Status != "cancelled" || time.Since(began) < grace {
					t.Fatalf("%+v after %v", h, time.Since(began))
				}
				eventually(t, "the child survived", func() bool { return !alive(child) })
				if _, err := os.Stat(filepath.Join(cwd, "cleaned")); command == "cleans up" && err != nil {
					t.Fatal("no SIGTERM before SIGKILL:", err)
				}
			})
		}
	}
}

// The shell stays running while a command that it left behind holds its output.
func TestStopEndsCommandThatOutlivesTheShell(t *testing.T) {
	for name, test := range map[string]struct {
		end    func(s *Service, h Handle, child int) error
		status string
	}{
		"kill": {func(s *Service, h Handle, _ int) error {
			_, err := s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond)
			return err
		}, "cancelled"},
		"stop":          {func(s *Service, _ Handle, _ int) error { return s.CancelOwner(context.Background(), "owner") }, "cancelled"},
		"close":         {func(s *Service, _ Handle, _ int) error { return s.Close() }, "cancelled"},
		"output closes": {func(_ *Service, _ Handle, child int) error { return syscall.Kill(child, syscall.SIGKILL) }, "completed"},
	} {
		t.Run(name, func(t *testing.T) {
			s, cwd := openTest(t, Config{}), t.TempDir()
			h := startTest(t, s, `timeout 20 sh -c 'echo $$ > child; exec sleep 20' &
until [ -s child ]; do sleep 0.01; done; echo started`, Options{Cwd: cwd})
			child := readPID(t, filepath.Join(cwd, "child"))
			eventually(t, "the shell did not end", func() bool { return syscall.Kill(h.PID, 0) == syscall.ESRCH })
			if h, err := s.Poll(context.Background(), "owner", h.ID); err != nil || !h.Running {
				t.Fatal(h, err)
			}
			began := time.Now()
			if err := test.end(s, h, child); err != nil {
				t.Fatal(err)
			}
			if name == "close" {
				s = openTest(t, Config{Root: s.cfg.Root})
			}
			if h = awaitTest(t, s, h); h.Status != test.status || h.ExitCode == nil || *h.ExitCode != 0 || time.Since(began) > 10*time.Second {
				t.Fatalf("%+v after %v", h, time.Since(began))
			}
			eventually(t, "the child survived", func() bool { return !alive(child) })
		})
	}
}

func TestKillSparesDetachedProcessOfEndedParent(t *testing.T) {
	s, cwd := openTest(t, Config{}), t.TempDir()
	h := startTest(t, s, `perl -MPOSIX=setsid -e 'fork and exit; setsid(); exec "sh", "-c", "echo \$\$ > detached; exec sleep 60"' > /dev/null 2>&1; timeout 60 sh -c 'echo $$ > child; exec sleep 60'; echo end`, Options{Cwd: cwd})
	detached, child := readPID(t, filepath.Join(cwd, "detached")), readPID(t, filepath.Join(cwd, "child"))
	if h, err := s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond); err != nil || h.Status != "cancelled" {
		t.Fatal(h, err)
	}
	eventually(t, "the child survived", func() bool { return !alive(child) })
	if !alive(detached) {
		t.Fatal("the detached process was ended")
	}
}

func TestCompletionEndsOnlyTheGroupOfTheShell(t *testing.T) {
	s, cwd := openTest(t, Config{}), t.TempDir()
	h := awaitTest(t, s, startTest(t, s, `sleep 60 & echo $! > same
timeout 60 sh -c 'echo $$ > other; exec sleep 60' > /dev/null 2>&1 &
until [ -s other ]; do sleep 0.01; done; echo end`, Options{Cwd: cwd}))
	same, other := readPID(t, filepath.Join(cwd, "same")), readPID(t, filepath.Join(cwd, "other"))
	if h.Status != "completed" || h.ExitCode == nil || *h.ExitCode != 0 {
		t.Fatalf("%+v", h)
	}
	eventually(t, "the child in the shell's group survived", func() bool { return !alive(same) })
	if !alive(other) {
		t.Fatal("the child in another group was ended")
	}
}

// fakePS puts a ps before the real one on the PATH of the monitors.
func fakePS(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestKillEndsCommandStartedAfterTheList(t *testing.T) {
	cwd := t.TempDir()
	fakePS(t, fmt.Sprintf(`cd '%s'
/bin/ps "$@"
touch listed
until [ -s second ]; do sleep 0.01; done
`, cwd))
	s := openTest(t, Config{})
	h := startTest(t, s, `timeout 60 sh -c 'echo $$ > first; until [ -e listed ]; do sleep 0.01; done'
timeout 60 sh -c 'echo $$ > second; exec sleep 60'; echo end`, Options{Cwd: cwd})
	readPID(t, filepath.Join(cwd, "first"))
	if h, err := s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond); err != nil || h.Status != "cancelled" {
		t.Fatal(h, err)
	}
	second := readPID(t, filepath.Join(cwd, "second"))
	eventually(t, "the second command survived", func() bool { return !alive(second) })
}

func TestKillSparesProcessWithReusedID(t *testing.T) {
	cwd := t.TempDir()
	other := exec.Command("sh", "-c", `trap "" TERM; echo $$ > other; exec sleep 60`)
	other.Dir, other.SysProcAttr = cwd, &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	pid := readPID(t, filepath.Join(cwd, "other"))
	fakePS(t, fmt.Sprintf(`cd '%s'
if [ -e listed ]; then
	echo %d 1 Fri Jan 2 00:00:00 2026
	exit
fi
echo %d $(cat shell) Thu Jan 1 00:00:00 2026
touch listed
`, cwd, pid, pid))
	s := openTest(t, Config{})
	h := startTest(t, s, `echo $$ > shell; exec sleep 60`, Options{Cwd: cwd})
	eventually(t, "the shell did not start", func() bool { raw, _ := os.ReadFile(filepath.Join(cwd, "shell")); return len(raw) > 0 })
	if h, err := s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond); err != nil || h.Status != "cancelled" {
		t.Fatal(h, err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "listed")); err != nil {
		t.Fatal("no list was made:", err)
	}
	if !alive(pid) {
		t.Fatal("a process with a reused ID was ended")
	}
}

func TestKillWithoutListEndsTheGroupOfTheShell(t *testing.T) {
	fakePS(t, "exit 1\n")
	s, cwd := openTest(t, Config{}), t.TempDir()
	h := startTest(t, s, `sleep 60 & echo $! > child; wait`, Options{Cwd: cwd})
	child := readPID(t, filepath.Join(cwd, "child"))
	if h, err := s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond); err != nil || h.Status != "cancelled" {
		t.Fatal(h, err)
	}
	eventually(t, "the child survived", func() bool { return !alive(child) })
}
