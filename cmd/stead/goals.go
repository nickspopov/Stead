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
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

// goalsCommand is an explicit operator escape from a blocked goal budget. It
// never invokes a provider and never changes token counters or unknown usage.
func goalsCommand(args []string) error {
	return goalsCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}
func goalsCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead goals get|pause|resume|clear [--home PATH] --conversation ID\nProvider-free owner administration. Stop this home's runtime first. Resume durably requests work on next startup and rejects exhausted/unknown bounded budgets; clear cancels without claiming achievement or writing off usage.")
	}
	if len(args) == 0 {
		return errors.New("usage: stead goals get|pause|resume|clear [--home PATH] --conversation ID")
	}
	if args[0] == "--help" || args[0] == "-h" {
		usage()
		return nil
	}
	switch args[0] {
	case "get", "pause", "resume", "clear":
	default:
		return fmt.Errorf("unknown goals command %q", args[0])
	}
	flags := flag.NewFlagSet("goals "+args[0], flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	conversation := flags.String("conversation", "", "exact existing conversation ID (required)")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*home) == "" || strings.TrimSpace(*conversation) == "" {
		return errors.New("goals requires --conversation ID, with no positional arguments")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return errors.New("goals requires an initialized --home")
	}
	configData, err := os.ReadFile(filepath.Join(absolute, "config.json"))
	if err != nil {
		return errors.New("goals requires an initialized --home")
	}
	var configured map[string]json.RawMessage
	if err = json.Unmarshal(configData, &configured); err != nil || configured == nil {
		return errors.New("invalid home configuration")
	}
	owner, err := service.Acquire(absolute)
	if err != nil {
		if errors.Is(err, service.ErrOwned) {
			return errors.New("goals requires an idle home; stop its runtime first (stead stop), then retry")
		}
		return err
	}
	defer owner.Close()
	path := filepath.Join(absolute, "state.sqlite")
	info, err := os.Lstat(path)
	if err != nil {
		return errors.New("goals requires an existing state.sqlite; no runtime or provider was started")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("goal state database must be an existing regular file, not a symlink")
	}
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	// Validate the supplied session without loading its history or making a new one.
	ids, err := db.ListConversations(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, id := range ids {
		if id == *conversation {
			found = true
			break
		}
	}
	if !found {
		return errors.New("goal conversation not found in this home")
	}
	manager, err := harness.New(db, nil)
	if err != nil {
		return err
	}
	runtime := &engine.Engine{Store: db, Harness: manager}
	view, err := manager.View(*conversation, false)
	if err != nil {
		return err
	}
	goal, err := view.GoalGet(ctx)
	if err != nil {
		return err
	}
	if args[0] != "get" {
		if goal == nil {
			return harness.ErrNotFound
		}
		if goal.Status != "active" {
			return harness.ErrConflict
		}
		// The home lock excludes the daemon, so this check holds for the write.
		if _, err = runtime.ResidentEpoch(ctx, *conversation); err != nil {
			return err
		}
		switch args[0] {
		case "pause":
			err = runtime.SuspendGoal(ctx, *conversation, "paused by owner")
		case "resume":
			err = runtime.ResumeGoalWork(ctx, *conversation)
		case "clear":
			goal, err = view.GoalClear(ctx, true)
		}
		if err != nil {
			return err
		}
	}
	guidance, err := runtime.GoalPrompt(ctx, *conversation)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Goal    *harness.Goal `json:"goal"`
		Runtime string        `json:"runtime,omitempty"`
	}{goal, guidance})
}
