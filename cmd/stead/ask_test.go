package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

func TestTerminalEndsDoneOrFailedOnOneLine(t *testing.T) {
	var out bytes.Buffer
	f := &follower{view: newView(&out, "coder", false, false)}
	f.view.cursor = 9
	if err := f.terminal(outcome{State: "done", Answer: "Which option?"}); err != nil {
		t.Fatalf("done with a question in the answer: %v", err)
	}
	err := f.terminal(failure(errors.New("daemon gone\nreconnect failed")))
	var exit exitError
	if !errors.As(err, &exit) || exit.code != exitFailed {
		t.Fatalf("err %v", err)
	}
	want := "cursor: 9\nDONE\ncursor: 9\nFAILED: daemon gone\\nreconnect failed\n"
	if got := untimed(out.String()); got != want {
		t.Fatalf("lines %q", got)
	}
}

func TestParseInterspersedAcceptsFlagsAfterTheMessage(t *testing.T) {
	flags := flag.NewFlagSet("ask", flag.ContinueOnError)
	follow := flags.Bool("follow", false, "")
	name := flags.String("name", "", "")
	positional, err := parseInterspersed(flags, []string{"--name", "x", "fix the bug", "--follow"})
	if err != nil || !*follow || *name != "x" || len(positional) != 1 || positional[0] != "fix the bug" {
		t.Fatalf("got %v %v %q %t", positional, err, *name, *follow)
	}
	if positional, _ = parseInterspersed(flag.NewFlagSet("ask", flag.ContinueOnError), []string{"-"}); len(positional) != 1 || positional[0] != "-" {
		t.Fatalf("stdin marker parsed as %v", positional)
	}
}

func TestEmptyConversationIsNotAnOmittedOne(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "requests", "other.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(out io.Writer) error{
		"ask": func(out io.Writer) error {
			return askCommand(t.Context(), []string{"--home", home, "--conversation", "", "hi"}, nil, out)
		},
		"ask name": func(out io.Writer) error {
			return askCommand(t.Context(), []string{"--home", home, "--name", "", "hi"}, nil, out)
		},
		"events": func(out io.Writer) error {
			return eventsCommand(t.Context(), []string{"--home", home, "--name", "x", "--conversation="}, out)
		},
		"dump": func(out io.Writer) error {
			return contextDump([]string{"--home", home, "--conversation", " "}, out, io.Discard)
		},
	} {
		var out strings.Builder
		if err := run(&out); err == nil || !strings.Contains(err.Error(), "it is empty") || out.Len() != 0 {
			t.Errorf("%s: error %v, output %q", name, err, out.String())
		}
	}
}

func TestUsageErrorExitsTwoAndHelpSucceeds(t *testing.T) {
	var exit exitError
	if !errors.As(usageError(errors.New("bad")), &exit) || exit.code != exitUsage {
		t.Fatalf("usage error = %#v", exit)
	}
	if usageError(flag.ErrHelp) != nil {
		t.Fatal("--help must succeed")
	}
}

func TestRowsPrintIDsAndHideToolsUnlessVerbose(t *testing.T) {
	text := func(s string) *localapi.BoundedText { return &localapi.BoundedText{Text: s} }
	rows := []localapi.Row{
		{ID: 1, Kind: localapi.RowUser, Text: text("fix it"), Source: &localapi.Source{Kind: "owner"}},
		{ID: 2, Kind: localapi.RowStep, Step: &localapi.Step{CallID: "c1", Code: *text("run()\nmore"), Status: localapi.StepRunning}},
		{ID: 3, Kind: localapi.RowStep, Step: &localapi.Step{CallID: "c1", Code: *text("run()\nmore"), Status: localapi.StepError, Error: text("boom")}},
		{ID: 4, Kind: localapi.RowUser, Text: text("[bash-done]\n{}"), Source: &localapi.Source{Kind: "host", Event: "bash-done"}},
		{ID: 5, Kind: localapi.RowAssistant, Text: text("Fixed.\nAll green.")},
	}
	var plain, verbose bytes.Buffer
	for _, v := range []*view{newView(&plain, "coder", false, false), newView(&verbose, "coder", true, false)} {
		for _, row := range rows {
			v.row(row)
		}
	}
	if want := "coder: Fixed.\n  All green.\n"; untimed(plain.String()) != want {
		t.Fatalf("plain:\n%s", plain.String())
	}
	if want := "input: fix it\ntool: run() …\ntool: run() … -> error: boom\nevent: [bash-done] …\ncoder: Fixed.\n  All green.\n"; untimed(verbose.String()) != want {
		t.Fatalf("verbose:\n%s", verbose.String())
	}
}

func TestJSONEventsCarryTypeTimeAndCursor(t *testing.T) {
	var out bytes.Buffer
	v := newView(&out, "coder", false, true)
	v.cursor = 7
	v.row(localapi.Row{ID: 8, Kind: localapi.RowAssistant, Text: &localapi.BoundedText{Text: "hi"}})
	var e map[string]any
	if err := json.Unmarshal(out.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e["type"] != "agent" || e["text"] != "hi" || e["cursor"] != float64(7) || e["time"] == "" {
		t.Fatalf("event %v", e)
	}
}

func TestChildrenPrintActiveAtStartThenChanges(t *testing.T) {
	var out bytes.Buffer
	f := &follower{view: newView(&out, "coder", false, false)}
	agents := []localapi.WorkAgent{{ID: "a", Name: "old", Status: "completed"}, {ID: "b", Name: "worker", Status: "running"}, {ID: "c", Name: "builder", Status: "waiting"}}
	f.diffChildren(agents)
	agents[1].Status = "failed"
	agents[1].Error = &localapi.BoundedText{Text: "provider down\nmore"}
	f.diffChildren(agents)
	agents[1].Status, agents[1].Error = "running", nil
	f.diffChildren(agents)
	agents[1].Status, agents[2].Status = "completed", "completed"
	f.diffChildren(agents)
	want := "child worker started\nchild builder waiting\nchild worker failed: provider down …\nchild worker started\nchild worker done\nchild builder done\n"
	if got := untimed(out.String()); got != want {
		t.Fatalf("lines %q", got)
	}
}

func TestPlainLinesStartWithLocalTime(t *testing.T) {
	var out bytes.Buffer
	v := newView(&out, "coder", false, false)
	at := time.Date(2026, 1, 2, 12, 1, 3, 0, time.Local)
	v.row(localapi.Row{ID: 1, Kind: localapi.RowAssistant, Text: &localapi.BoundedText{Text: "hi"}, CreatedAt: &at})
	v.cursor = 1
	v.end(event{}, "DONE")
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if lines[0] != "[12:01:03] coder: hi" || untimed(lines[1]+"\n"+lines[2]) != "cursor: 1\nDONE" {
		t.Fatalf("lines %q", lines)
	}
}

// untimed drops the [HH:MM:SS] prefix of every line.
func untimed(text string) string {
	return timePrefix.ReplaceAllString(text, "")
}

var timePrefix = regexp.MustCompile(`(?m)^\[\d\d:\d\d:\d\d\] `)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestTerminalReportsOutputWriteErrors(t *testing.T) {
	f := &follower{view: newView(failingWriter{}, "coder", false, false)}
	err := f.terminal(outcome{State: "done"})
	var exit exitError
	if !errors.As(err, &exit) || exit.code != exitFailed || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err %v", err)
	}
}

func TestSameDirResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	resolved, _ := filepath.EvalSymlinks(dir)
	if !sameDir(resolved, link) || !sameDir(dir+"/", dir) || sameDir(dir, t.TempDir()) {
		t.Fatal("sameDir")
	}
}

func TestFollowErrorNamesALostDaemon(t *testing.T) {
	if err := followError(context.Background(), errors.New("dial unix: connection refused")); !strings.HasPrefix(err.Error(), "daemon unavailable: ") {
		t.Fatalf("err %v", err)
	}
	apiErr := &localclient.Error{Status: 404, Code: "not_found", Message: "conversation"}
	if err := followError(context.Background(), apiErr); err != apiErr {
		t.Fatalf("err %v", err)
	}
}
