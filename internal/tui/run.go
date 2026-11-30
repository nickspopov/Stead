package tui

import (
	"context"
	"errors"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// ErrNotTerminal reports that stdin or stdout is not an interactive terminal.
var ErrNotTerminal = errors.New("stead-tui needs an interactive terminal (stdin and stdout must be a TTY); for scripts use stead status or stead timing")

// CheckTerminal returns ErrNotTerminal unless stdin and stdout are terminals.
func CheckTerminal() error {
	if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
		return ErrNotTerminal
	}
	return nil
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// Run draws the TUI until the user quits or ctx ends. Bubble Tea restores the
// terminal on exit and on panics in Update, View and commands; all client I/O
// runs as commands, so a client panic restores the terminal too. The TUI
// shows the daemon's default profile.
func Run(ctx context.Context, client *localclient.Client, home string) error {
	if err := CheckTerminal(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	program := tea.NewProgram(New(ctx, client.Profile(localapi.DefaultProfile), home), tea.WithContext(ctx), tea.WithAltScreen())
	_, err := program.Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}
