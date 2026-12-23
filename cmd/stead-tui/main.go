// Command stead-tui attaches the terminal UI to the running daemon of one home.
// It never starts the daemon, takes the owner lock or opens home databases.
//
// It is a separate binary because Bubble Tea's package init queries the
// terminal (OSC 11 + DSR) in every process that links it: inside stead, each
// interactive command would wait up to 5 s on terminals that do not answer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/nickspopov/stead/internal/service"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/tui"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "stead-tui:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("stead-tui", flag.ContinueOnError)
	home := flags.String("home", service.DefaultHome(), "agent home whose daemon to attach to")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	if err = tui.CheckTerminal(); err != nil {
		return err
	}
	client, profile, err := attach(absolute)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	return tui.Run(ctx, client, profile, absolute)
}

// attach connects to the daemon of home, or for an agent under a host root to
// the host, and names the profile to show.
func attach(home string) (*localclient.Client, string, error) {
	owner, profile, start := home, localapi.DefaultProfile, "stead daemon --home "+home
	if root, hosted := service.HostedRoot(home); hosted {
		owner, profile = root, filepath.Base(home)
	}
	if _, err := os.Stat(filepath.Join(owner, "host.json")); err == nil {
		start = "stead host start"
	}
	client, err := localclient.New(owner)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("Stead is not running. Start it with: %s", start)
	}
	return client, profile, err
}
