package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

type runTimingView struct {
	store.RunTiming
	WallNS  int64  `json:"wallNs"`
	IdleNS  int64  `json:"idleNs"`
	QueueNS *int64 `json:"queueNs,omitempty"`
}

// timingCommand reads SQLite directly and never acquires the engine owner lock.
func timingCommand(args []string) error {
	return timingCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}

func timingCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("timing", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = func() {
		fmt.Fprintln(diagnostic, "Usage: stead timing [--home PATH] --conversation ID [--last N] [--json]\nRead-only per-run model/tool/idle time. Safe while the runtime is running.")
	}
	home := flags.String("home", defaultHome(), "agent home")
	conversation := flags.String("conversation", "", "existing conversation ID (required)")
	last := flags.Int("last", 10, "number of newest runs, 1..100")
	asJSON := flags.Bool("json", false, "print JSON")
	events := flags.String("events", "", "print every recorded event of one run ID instead of the table")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*home) == "" || strings.TrimSpace(*conversation) == "" {
		return errors.New("timing requires --conversation ID, with no positional arguments")
	}
	path := filepath.Join(*home, "state.sqlite")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("state database must be an existing regular file, not a symlink")
	}
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	if *events != "" {
		return printRunEvents(ctx, db, *events, out)
	}
	runs, err := db.RecentRuns(ctx, *conversation, *last)
	if errors.Is(err, store.ErrNoRunTimings) {
		return errors.New("this home has not been opened by a V2.3+ runtime yet; no run timings are recorded")
	}
	if err != nil {
		return err
	}
	queue, err := taskQueueWaits(ctx, filepath.Join(*home, "tasks.sqlite"), runs)
	if err != nil {
		return err
	}
	views := make([]runTimingView, len(runs))
	for i, run := range runs {
		if run.Status == "running" {
			run.FinishedNS = 0
		}
		views[i] = runTimingView{RunTiming: run, QueueNS: queue[run.RunID]}
		if run.StartedNS > 0 && run.FinishedNS >= run.StartedNS {
			views[i].WallNS = run.FinishedNS - run.StartedNS
			views[i].IdleNS = views[i].WallNS - run.ModelNS - run.ToolNS
		}
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(struct {
			Conversation string          `json:"conversation"`
			Runs         []runTimingView `json:"runs"`
		}{*conversation, views})
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "RUN\tSTATUS\tSTARTED\tFINISHED\tWALL\tMODEL\tTOOL\tIDLE\tQUEUE\tFAILED")
	for _, v := range views {
		wall, idle, queueText := "-", "-", "-"
		if v.WallNS > 0 {
			wall, idle = seconds(v.WallNS), seconds(v.IdleNS)
		}
		if v.QueueNS != nil {
			queueText = seconds(*v.QueueNS)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d/%s\t%d/%s\t%s\t%s\t%d\n", v.RunID, v.Status, clock(v.StartedNS), clock(v.FinishedNS), wall, v.ModelCalls, seconds(v.ModelNS), v.ToolCalls, seconds(v.ToolNS), idle, queueText, v.Failed)
	}
	return w.Flush()
}

// taskQueueWaits maps task-driven runs (input key task:<work id>) to the time
// from work eligibility to run start. A missing tasks database means no data.
func taskQueueWaits(ctx context.Context, path string, runs []store.RunTiming) (map[string]*int64, error) {
	waits := map[string]*int64{}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return waits, nil
	}
	uri := &url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"mode": {"ro"}, "_pragma": {"query_only(1)", "busy_timeout(5000)"}}.Encode()}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	for _, run := range runs {
		workID, ok := strings.CutPrefix(run.InputKey, "task:")
		if !ok || run.StartedNS == 0 {
			continue
		}
		var eligibleNS int64
		err = db.QueryRowContext(ctx, `SELECT MAX(created_ns,scheduled_ns) FROM work WHERE id=?`, workID).Scan(&eligibleNS)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read task queue time: %w", err)
		}
		wait := run.StartedNS - eligibleNS
		waits[run.RunID] = &wait
	}
	return waits, nil
}

func seconds(ns int64) string {
	return fmt.Sprintf("%.1fs", time.Duration(ns).Seconds())
}

func clock(ns int64) string {
	if ns == 0 {
		return "-"
	}
	return time.Unix(0, ns).Format("01-02 15:04:05")
}

// printRunEvents lists one run's model, tool and host-phase events with the
// gap since the previous event, so unexplained time is visible per step.
func printRunEvents(ctx context.Context, db *store.Store, runID string, out io.Writer) error {
	events, err := db.RunEvents(ctx, runID)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STARTED\tKIND\tDETAIL\tSTATUS\tDURATION\tGAP")
	var previous int64
	for _, e := range events {
		gap := "-"
		if previous > 0 {
			gap = time.Duration(e.StartedNS - previous).Round(time.Millisecond).String()
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", time.Unix(0, e.StartedNS).Format("15:04:05.000"), e.Kind, e.Detail, e.Status, time.Duration(e.FinishedNS-e.StartedNS).Round(time.Millisecond), gap)
		previous = e.FinishedNS
	}
	return w.Flush()
}
