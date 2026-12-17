package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/tasks"
)

// A local steer typed while a Slack turn runs is queued as its own turn: the
// Slack turn answers only its own input and the local answer stays local.
func TestLocalSteerNeverJoinsASlackTurn(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 4)}
	f := newFixture(t, p, "")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	slackAnswer := make(chan string, 1)
	go func() {
		answer, _ := f.e.RespondInput(ctx, routed, "slack:1", "block: slack turn")
		slackAnswer <- answer
	}()
	<-p.started
	r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "steer", ConversationID: routed, Text: "LOCAL marker", Mode: host.ModeSteer})
	if err != nil || r.Mode != host.ModeFollowUp {
		t.Fatalf("local steer into a Slack root: %+v %v", r, err)
	}
	close(p.release)
	if answer := <-slackAnswer; answer != "answer to block: slack turn" {
		t.Fatalf("the Slack turn answered local input: %q", answer)
	}
	waitWork(t, f.h, "steer", "completed")
	history, err := f.e.Store.Messages(ctx, routed)
	if err != nil {
		t.Fatal(err)
	}
	if last := history[len(history)-1]; last.Text != "answer to LOCAL marker" {
		t.Fatalf("local answer %+v", last)
	}
	if f.slack.count() != 0 {
		t.Fatalf("local answer reached Slack: %+v", f.slack.sent)
	}
}

// Without an attached Slack service, Stop still cancels a local turn.
func TestStopOfALocalTurnInASlackRootWithSlackDown(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 4)}
	f := newFixture(t, p, "")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "run", ConversationID: routed, Text: "block: local"}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	// An attached service that fails its own stop is not bypassed.
	f.h.SlackStop = func(string) error { return errors.New("ledger busy") }
	r, err := f.h.Stop(ctx, host.StopRequest{RequestID: "stop-attached", ConversationID: routed})
	if err != nil || r.Detail != "stop partially failed: ledger busy" {
		t.Fatalf("attached stop %+v %v", r, err)
	}
	if _, status, err := f.e.Store.LatestRun(ctx, routed); err != nil || status != "running" {
		t.Fatalf("attached Slack stop error fell back to the engine: %s %v", status, err)
	}
	f.h.SlackStop = func(string) error { return host.ErrTransportDisabled }
	r, err = f.h.Stop(ctx, host.StopRequest{RequestID: "stop", ConversationID: routed})
	if err != nil || r.Detail != "" || r.RunID == "" {
		t.Fatalf("stop %+v %v", r, err)
	}
	waitWork(t, f.h, "run", "cancelled", "failed")
	if _, status, err := f.e.Store.LatestRun(ctx, routed); err != nil || status == "running" {
		t.Fatalf("run still %s %v", status, err)
	}
}

// files.send from a run that answers locally registers a local artifact; a
// Slack-delivering run of the same root still uploads to Slack.
func TestSendFileFollowsTheRunDestination(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	if err = os.MkdirAll(f.h.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.h.ArtifactDir, "report.txt")
	if err = os.WriteFile(staged, []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	if receipt, err := f.h.SendFile(tasks.WithRunDestination(ctx, routed, ""), routed, staged, "Report"); err != nil || receipt == nil {
		t.Fatalf("local run receipt %+v %v", receipt, err)
	}
	if list, err := f.h.LocalArtifacts(ctx, routed); err != nil || len(list) != 1 || f.slack.count() != 0 {
		t.Fatalf("local run file: artifacts %+v %v, Slack %+v", list, err, f.slack.files)
	}
	for _, c := range []context.Context{ctx, tasks.WithRunDestination(ctx, routed, routed)} {
		if receipt, err := f.h.SendFile(c, routed, staged, "Report"); err != nil || receipt != nil {
			t.Fatalf("Slack run receipt %+v %v", receipt, err)
		}
	}
	if list, _ := f.h.LocalArtifacts(ctx, routed); len(list) != 1 || len(f.slack.files) != 2 {
		t.Fatalf("Slack run files: artifacts %d, Slack %+v", len(list), f.slack.files)
	}
}
