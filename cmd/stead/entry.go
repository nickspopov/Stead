package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/service"
)

const usage = `Stead: the owner's personal agent.

Usage: stead COMMAND [flags]    (stead COMMAND --help for details)

Run:
  desktop            open the desktop app (Stead.app of this release)
  tui                open the terminal UI attached to the running daemon
  web token          create|list|revoke device tokens of the web gateway (config "web")
  phone              pair|status|revoke the iPhone app on the local network (--root)
  chat               interactive console chat (stopped runtime only)
  ask                send a message to the running agent; --follow streams until done; --stop
  deliver            admit a channel message from another program as non-owner work
  resident message   queue one message for this agent's Resident while it is on (receipt only)
  tasks              list conversations with their state (working, failed, idle)
  events             print or follow a conversation's progress (--after CURSOR), and its state
  daemon | slack     run the runtime in the foreground (slack adds Slack)
  host               run every agent under a root in one daemon (--root, $STEAD_ROOT)
  host start|stop|restart|uninstall
                     control the root's background service
  agent              create|list|switch|rename|stop|start|delete agents of the root
  agent slack ID manifest|set-tokens
                     print an agent's Slack app manifest; store its tokens in the Keychain (--root)
  init               create a new agent home

Service:
  status             service, daemon and model state
  start | restart    start the service (stead-service), or restart it (starts it when down)
  stop               stop the running runtime
  logs [-f]          tail the service logs of the home

Model:
  model              show the home default model
  model list         list the model catalog
  model set MODEL    change the default (live when the daemon runs)

Auth:
  auth login|status  provider OAuth login for this home
  voice set-key|remove-key|status
                     OpenAI API key for voice, shared by a host root's agents (read from stdin)

Memory & admin:
  memory, palace, goals, skills, mcp, context, timing

Every command except host, agent and phone takes --home PATH or --agent ID (an agent under the root:
$STEAD_ROOT, else ~/.stead; also as stead --agent ID COMMAND). Without them: $STEAD_AGENT, $STEAD_HOME, the agent chosen by
stead agent switch, else <root>/agents/default. Under a host root, stead status and stead logs
without a selection cover all agents.`

func parseHome(flags *flag.FlagSet, args []string, home *string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	absolute, err := filepath.Abs(*home)
	*home = absolute
	return err
}

// release is the bundle that holds the running binary, from
// <bundle>/bin/stead; the bundle directory name is the release ID.
func release() (bundle string, err error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(executable)), nil
}

func statusCommand(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	home := flags.String("home", defaultHome(), "agent home")
	asJSON := flags.Bool("json", false, "print the service status as JSON")
	if err := parseHome(flags, args, home); err != nil {
		return err
	}
	if root := defaultRoot(); homeImplicit() && isHostRoot(root) {
		return rootStatus(out, root, *asJSON)
	}
	if isHostRoot(*home) {
		return rootStatus(out, *home, *asJSON)
	}
	status, statusErr := service.Request(context.Background(), *home, "status")
	if statusErr != nil {
		status, statusErr = service.ReadStatus(*home)
	}
	if *asJSON {
		if statusErr != nil {
			return statusErr
		}
		return json.NewEncoder(out).Encode(status)
	}
	fmt.Fprintln(out, "Home:", *home)
	switch {
	case errors.Is(statusErr, os.ErrNotExist):
		fmt.Fprintln(out, "Service: never started")
	case statusErr != nil:
		fmt.Fprintln(out, "Service: unknown:", statusErr)
	case status.Running:
		fmt.Fprintf(out, "Service: running (%s, %s, pid %d)\n", status.Mode, status.State, status.PID)
	default:
		fmt.Fprintf(out, "Service: not running (intent %s, last state %s)\n", status.Intent, status.State)
	}
	if root, hosted := hostedRoot(*home); hosted {
		return hostedStatus(out, root, filepath.Base(*home))
	}
	if client, err := localclient.New(*home); err == nil {
		defer client.Close()
		if info, err := client.Info(context.Background()); err == nil {
			d := info.DefaultModel
			fmt.Fprintf(out, "Daemon API: reachable (protocol %d, Slack %t)\n", info.ProtocolVersion, info.SlackEnabled)
			fmt.Fprintln(out, "Default model:", modelSelection{Provider: d.Provider, Model: d.Model, Thinking: d.Thinking})
			return printRelease(out)
		}
	}
	fmt.Fprintln(out, "Daemon API: not reachable")
	var c config
	if data, err := os.ReadFile(filepath.Join(*home, "config.json")); err != nil {
		fmt.Fprintln(out, "Config: missing (not an initialized home; stead init)")
	} else if err = json.Unmarshal(data, &c); err != nil {
		fmt.Fprintln(out, "Config: invalid:", err)
	} else {
		fmt.Fprintln(out, "Default model:", modelSelection{Provider: c.Provider, Model: c.Model, Thinking: c.Thinking})
	}
	return printRelease(out)
}

func printRelease(out io.Writer) error {
	bundle, err := release()
	if err != nil {
		return err
	}
	if filepath.Base(filepath.Dir(bundle)) == "releases" {
		_, err = fmt.Fprintln(out, "Release:", filepath.Base(bundle))
	} else {
		_, err = fmt.Fprintln(out, "Release: not a release bundle (development build)")
	}
	return err
}

func logsCommand(args []string) error {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	home := flags.String("home", defaultHome(), "agent home")
	follow := flags.Bool("f", false, "follow the logs")
	lines := flags.Int("n", 40, "lines per log")
	if err := parseHome(flags, args, home); err != nil {
		return err
	}
	if root, hosted := hostedRoot(*home); hosted {
		// Hosted agents log into the host's logs.
		fmt.Fprintf(os.Stderr, "%s is an agent of the stead host at %s; showing the host logs of all agents\n", *home, root)
		*home = root
	}
	var files []string
	for _, name := range []string{"stderr.log", "stdout.log"} {
		path := filepath.Join(*home, "service", name)
		if _, err := os.Stat(path); err == nil {
			files = append(files, path)
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("no service logs in %s", filepath.Join(*home, "service"))
	}
	tail, err := exec.LookPath("tail")
	if err != nil {
		return err
	}
	command := []string{"tail", "-n", fmt.Sprint(*lines)}
	if *follow {
		command = append(command, "-F")
	}
	return syscall.Exec(tail, append(command, files...), os.Environ())
}

// desktopCommand opens the Stead.app of this release, else ~/Applications/Stead.app.
func desktopCommand(args []string) error {
	flags := flag.NewFlagSet("desktop", flag.ContinueOnError)
	home := flags.String("home", defaultHome(), "agent home")
	if err := parseHome(flags, args, home); err != nil {
		return err
	}
	var candidates []string
	if bundle, err := release(); err == nil {
		candidates = append(candidates, filepath.Join(bundle, "Stead.app"))
	}
	candidates = append(candidates, filepath.Join(os.Getenv("HOME"), "Applications", "Stead.app"))
	running, attached := runningDesktop()
	for _, app := range candidates {
		if _, err := os.Stat(filepath.Join(app, "Contents", "MacOS", "stead-desktop")); err == nil {
			// A running app is only activated; --home applies at launch.
			output, err := exec.Command("open", "-a", app, "--args", "--home", *home).CombinedOutput()
			if err != nil {
				return fmt.Errorf("open %s: %v %s", app, err, strings.TrimSpace(string(output)))
			}
			switch {
			case !running:
				fmt.Println("Opened", app, "for", *home)
			case attached == *home:
				fmt.Println("Stead is already running for", *home, "and was brought to the front")
			default:
				if attached == "" {
					attached = "the home chosen in its window"
				}
				fmt.Printf("Stead is already running for %s and keeps it; it was brought to the front.\nTo open %s, quit Stead (Cmd-Q) and run stead desktop again.\n", attached, *home)
			}
			return nil
		}
	}
	return fmt.Errorf("Stead.app not found (looked in %s)", strings.Join(candidates, ", "))
}

// runningDesktop reports a running stead-desktop of this user and the --home it was started
// with ("" when it was started without one).
func runningDesktop() (bool, string) {
	output, err := exec.Command("ps", "-x", "-U", fmt.Sprint(os.Getuid()), "-o", "args=").Output()
	if err != nil {
		return false, ""
	}
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, "/Contents/MacOS/stead-desktop") {
			_, home, _ := strings.Cut(line, " --home ")
			return true, strings.TrimSpace(home)
		}
	}
	return false, ""
}

// tuiCommand replaces this process with the stead-tui binary next to it; see
// cmd/stead-tui for why the TUI is not linked into stead.
func tuiCommand(args []string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return err
	}
	binary := filepath.Join(filepath.Dir(executable), "stead-tui")
	if _, err = os.Stat(binary); err != nil {
		return fmt.Errorf("stead-tui not found next to %s", executable)
	}
	if !homeGiven {
		args = append(args, "--home", defaultHome())
	}
	return syscall.Exec(binary, append([]string{"stead-tui"}, args...), os.Environ())
}
