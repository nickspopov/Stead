package mcp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOwnedStdioDescendantFixture(t *testing.T) {
	mode := os.Getenv("MCP_OWNED_FIXTURE")
	if mode == "" {
		return
	}
	// Child is in the server's group, has redirected stdio, and ignores TERM.
	child := exec.Command("/bin/bash", "-c", `trap '' TERM; echo $$ > "$1"; exec /bin/sleep 60`, "fixture", os.Getenv("MCP_CHILD_PIDFILE"))
	child.Env = []string{}
	if e := child.Start(); e != nil {
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv("MCP_LEADER_PIDFILE"), []byte(strconv.Itoa(os.Getpid())), 0600)
	// Wait for the child to install TERM handling before testing shutdown.
	ready := false
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if _, e := os.Stat(os.Getenv("MCP_CHILD_PIDFILE")); e == nil {
			ready = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !ready {
		os.Exit(5)
	}
	if mode == "exit" {
		time.Sleep(50 * time.Millisecond)
		os.Exit(0)
	}
	if mode == "invalid" {
		_, _ = os.Stdout.WriteString("{invalid MCP JSON\n")
		select {}
	}
	if mode == "handshake" {
		select {}
	}
	if e := fixtureServer().Run(context.Background(), &sdk.StdioTransport{}); e != nil {
		os.Exit(3)
	}
	os.Exit(0)
}
func waitPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, e := os.ReadFile(path)
		if e == nil {
			pid, e := strconv.Atoi(strings.TrimSpace(string(b)))
			if e == nil {
				return pid
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("pidfile unavailable %s", path)
	return 0
}
func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		out, _ := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("owned process survived: %d", pid)
}
func ownedFixture(t *testing.T, mode string) (*Manager, string, string) {
	t.Helper()
	m, home := newManager(t)
	child := filepath.Join(home, "child")
	leader := filepath.Join(home, "leader")
	writeConfig(t, home, map[string]ServerConfig{"fixture": {Transport: "stdio", Command: os.Args[0], Args: []string{"-test.run=^TestOwnedStdioDescendantFixture$"}, Env: map[string]string{"MCP_OWNED_FIXTURE": mode, "MCP_CHILD_PIDFILE": child, "MCP_LEADER_PIDFILE": leader}}})
	return m, child, leader
}
func TestOwnedStdioCloseKillsTERMInsensitiveDescendantsAndReapsLeader(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "serve")
	if _, e := m.ListTools(context.Background(), "fixture"); e != nil {
		t.Fatal(e)
	}
	child := waitPIDFile(t, childFile)
	leader := waitPIDFile(t, leaderFile)
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	assertProcessGone(t, child)
	if syscall.Kill(leader, 0) == nil {
		t.Fatal("leader not reaped")
	}
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
}
func TestOwnedStdioLeaderExitCleansResidualGroup(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "exit")
	_, e := m.ListTools(context.Background(), "fixture")
	if e == nil {
		t.Fatal("fixture exited without handshake")
	}
	child := waitPIDFile(t, childFile)
	leader := waitPIDFile(t, leaderFile)
	assertProcessGone(t, child)
	if syscall.Kill(leader, 0) == nil {
		t.Fatal("exited leader not reaped")
	}
}
func TestOwnedStdioInvalidHandshakeCleansGroup(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "invalid")
	_, e := m.ListTools(context.Background(), "fixture")
	if e == nil {
		t.Fatal("invalid handshake accepted")
	}
	assertProcessGone(t, waitPIDFile(t, childFile))
	if syscall.Kill(waitPIDFile(t, leaderFile), 0) == nil {
		t.Fatal("failed handshake leader not reaped")
	}
}
func TestOwnedStdioHandshakeCancellationCleansGroup(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "handshake")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, e := m.ListTools(ctx, "fixture")
	if e == nil {
		t.Fatal("handshake cancellation ignored")
	}
	assertProcessGone(t, waitPIDFile(t, childFile))
	if syscall.Kill(waitPIDFile(t, leaderFile), 0) == nil {
		t.Fatal("cancelled handshake leader not reaped")
	}
}
func TestOwnedStdioManagerCloseInterruptsActiveHandshake(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "handshake")
	done := make(chan error, 1)
	go func() { _, e := m.ListTools(context.Background(), "fixture"); done <- e }()
	child := waitPIDFile(t, childFile)
	leader := waitPIDFile(t, leaderFile)
	start := time.Now()
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("manager Close waited for operation timeout")
	}
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("interrupted handshake succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("handshake did not unblock")
	}
	assertProcessGone(t, child)
	if syscall.Kill(leader, 0) == nil {
		t.Fatal("active handshake leader not reaped")
	}
}
func TestOwnedStdioToolCancellationCleansGroupWithoutReplay(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "serve")
	if _, e := m.ListTools(context.Background(), "fixture"); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, e := m.CallTool(ctx, "fixture", "slow", nil)
	kind(t, e, "McpCancelled")
	assertProcessGone(t, waitPIDFile(t, childFile))
	if syscall.Kill(waitPIDFile(t, leaderFile), 0) == nil {
		t.Fatal("cancelled tool leader not reaped")
	}
}
func TestOwnedStdioManagerCloseInterruptsActiveTool(t *testing.T) {
	m, childFile, leaderFile := ownedFixture(t, "serve")
	if _, e := m.ListTools(context.Background(), "fixture"); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := m.CallTool(context.Background(), "fixture", "slow", nil); done <- e }()
	time.Sleep(50 * time.Millisecond)
	child := waitPIDFile(t, childFile)
	leader := waitPIDFile(t, leaderFile)
	start := time.Now()
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("Close waited on active tool")
	}
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("interrupted tool succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("tool did not unblock")
	}
	assertProcessGone(t, child)
	if syscall.Kill(leader, 0) == nil {
		t.Fatal("active tool leader not reaped")
	}
}
