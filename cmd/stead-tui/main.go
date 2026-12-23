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
	client, err := localclient.New(absolute)
	if errors.Is(err, os.ErrNotExist) {
		if _, hosted := os.Stat(filepath.Join(absolute, "host.json")); hosted == nil {
			return errors.New("Stead is not running. Start it with: stead host start")
		}
		return fmt.Errorf("daemon for %s is not running (no control socket); start it with: stead daemon --home %s", absolute, absolute)
	}
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	return tui.Run(ctx, client, absolute)
}
