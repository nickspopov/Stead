package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

const droppedDreamsDir = "deferred/dreams/"

func memoryCommand(args []string) error {
	return memoryCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}

// memoryCommandIO runs one-shot memory maintenance. Writes go through the
// memory lock and compare-and-swap, so a running runtime is fenced, not raced.
func memoryCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	if len(args) > 0 && args[0] == "remote" {
		return memoryRemoteCommand(ctx, args[1:], out, diagnostic, memory.PrivateGitHubID)
	}
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(diagnostic, memoryRemoteUsage)
		fmt.Fprintln(diagnostic, "Usage: stead memory drop-dreams [--home PATH]\nRemoves deferred/dreams/ from committed memory and the old dreaming state keys.")
		return nil
	}
	if len(args) == 0 || args[0] != "drop-dreams" {
		return errors.New("usage: stead memory drop-dreams [--home PATH]")
	}
	flags := flag.NewFlagSet("memory drop-dreams", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	home := flags.String("home", defaultHome(), "agent home")
	if err := flags.Parse(args[1:]); err != nil {
		return helpOK(err)
	}
	if flags.NArg() != 0 || strings.TrimSpace(*home) == "" {
		return errors.New("memory drop-dreams requires a non-empty --home, with no positional arguments")
	}
	root := filepath.Join(*home, "memory")
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("memory must be a directory, not a symlink or file")
	}
	mem, err := memory.Open(root)
	if err != nil {
		return err
	}
	snapshot, err := mem.Snapshot(ctx)
	if err != nil {
		return err
	}
	paths, err := mem.PathsAt(ctx, snapshot.Revision)
	if err != nil {
		return err
	}
	var removals []string
	for _, path := range paths {
		if strings.HasPrefix(path, droppedDreamsDir) {
			removals = append(removals, path)
		}
	}
	revision := snapshot.Revision
	if len(removals) > 0 {
		revision, err = mem.CommitAt(ctx, snapshot.Revision, nil, removals, "Drop deferred/dreams/: dreaming was replaced by reflection")
		if err != nil {
			return err
		}
	}
	db, err := store.Open(filepath.Join(*home, "state.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	keys, err := db.DeleteStatePrefix(ctx, "dreaming/")
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "removed %d files under %s; memory revision %s; deleted %d dreaming state keys\n", len(removals), droppedDreamsDir, revision, keys)
	return nil
}
