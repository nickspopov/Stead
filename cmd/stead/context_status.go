package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/store"
)

// contextStatusCommand is available even when context assembly prevents model
// inference. It reads SQLite directly and never acquires the engine owner lock.
func contextStatusCommand(args []string) error {
	return contextStatusCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}

func contextStatusCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead context status [--home PATH] --conversation ID\nRead-only compaction diagnostics. Safe while the runtime is running; no model call or history changes.")
	}
	if len(args) == 0 {
		return errors.New("usage: stead context status [--home PATH] --conversation ID")
	}
	if args[0] == "--help" || args[0] == "-h" {
		usage()
		return nil
	}
	if args[0] != "status" {
		return fmt.Errorf("unknown context command %q", args[0])
	}
	flags := flag.NewFlagSet("context status", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	conversation := flags.String("conversation", "", "existing conversation ID (required)")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*home) == "" || strings.TrimSpace(*conversation) == "" {
		return errors.New("context status requires --conversation ID, with no positional arguments")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(*home, "state.sqlite")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("context state database must be an existing regular file, not a symlink")
	}
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	runID, runStatus, err := db.LatestRun(ctx, *conversation)
	if err != nil {
		return err
	}
	runtime := &engine.Engine{Store: db}
	compaction, err := runtime.CompactionStatus(ctx, *conversation)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Conversation string                  `json:"conversation"`
		RunID        string                  `json:"runId,omitempty"`
		RunStatus    string                  `json:"runStatus,omitempty"`
		Compaction   engine.CompactionStatus `json:"compaction"`
	}{*conversation, runID, runStatus, compaction})
}
