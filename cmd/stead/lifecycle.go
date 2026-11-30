package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nickspopov/stead/internal/service"
)

// stderrDone flushes timestamped stderr before exit; nil when not enabled.
var stderrDone func()

// timestampStderr prefixes each line this process writes through os.Stderr
// with the local time, for the service logs. A Go panic still writes to fd 2
// directly, unprefixed.
func timestampStderr() {
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	out := os.Stderr
	os.Stderr = w
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		lines := bufio.NewScanner(r)
		lines.Buffer(make([]byte, 64<<10), 1<<20)
		for lines.Scan() {
			fmt.Fprintf(out, "%s %s\n", time.Now().Format("2006-01-02T15:04:05.000Z07:00"), lines.Text())
		}
		io.Copy(out, r)
	}()
	stderrDone = func() {
		os.Stderr = out
		w.Close()
		<-drained
	}
}

// startService starts home's launchd (macOS) or systemd user (Linux) service through the stead-service of the
// home's release (config "repository"; stead-service switch keeps it current).
func startService(home string, out, diagnostic io.Writer) error {
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return fmt.Errorf("agent home %s is not initialized: %w", home, err)
	}
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("%s/config.json: %w", home, err)
	}
	script := filepath.Join(c.Repository, "scripts", "stead-service")
	command := exec.CommandContext(context.Background(), script, "start", "--home", home)
	command.Stdout, command.Stderr = out, diagnostic
	if err = command.Run(); err != nil {
		return fmt.Errorf("%s start --home %s: %w", script, home, err)
	}
	return nil
}

// serviceCommand is stead start|stop|restart. A hosted agent goes through its
// host's API. Restart and start of a home whose daemon is down start its
// launchd or systemd service.
func serviceCommand(command, home string, out, diagnostic io.Writer) error {
	ctx := context.Background()
	action := command
	if command == "start" {
		action = "status"
	}
	status, err := service.Request(ctx, home, action)
	if root, hosted := hostedRoot(home); err != nil && hosted {
		client := hostAPI(ctx, root)
		if client == nil {
			return fmt.Errorf("%s is an agent of the stead host at %s, which is not running", home, root)
		}
		defer client.Close()
		return agentLifecycle(ctx, out, client, root, filepath.Base(home), command)
	}
	switch {
	case command == "start" && err == nil:
		_, err = fmt.Fprintln(out, "Service already running.")
		return err
	case command != "stop" && err != nil:
		if command == "restart" {
			fmt.Fprintf(diagnostic, "The daemon is not reachable (%v); starting the service.\n", err)
		}
		return startService(home, out, diagnostic)
	case err != nil:
		return err
	}
	data, _ := json.Marshal(status)
	_, err = fmt.Fprintln(out, string(data))
	return err
}
