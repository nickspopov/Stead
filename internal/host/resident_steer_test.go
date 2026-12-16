package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/provider"
)

// residentTurns blocks the first local turn and the Slack turn until released;
// the steered input gets an untargeted resident.reply, then a final.
type residentTurns struct {
	started             chan string
	releaseLocal, slack chan struct{}
}

func (p *residentTurns) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	text := lastUser(r)
	wait := func(release chan struct{}) error {
		p.started <- text
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	switch {
	case strings.Contains(text, "first local"):
		if err := wait(p.releaseLocal); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{Text: "stale answer to the first input alone"}, nil
	case strings.Contains(text, "also this"):
		if r.Messages[len(r.Messages)-1].Role == "tool" {
			return provider.Result{Text: "manual final"}, nil
		}
		code, _ := json.Marshal(map[string]string{"code": "print(stead.resident.reply('got both')['audience'])"})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "reply", Name: "python_repl", Arguments: code}}}, nil
	case strings.Contains(text, "slack turn"):
		if err := wait(p.slack); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{Text: "slack answer"}, nil
	}
	return provider.Result{Text: "answer to " + text}, nil
}

// A local steer joins the active local Resident turn of its epoch as a direct
// owner input that a Manual untargeted reply answers; it never joins a Slack
// turn, and a steer of another epoch is not admitted.
func TestLocalSteerJoinsActiveResidentTurn(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p := &residentTurns{started: make(chan string, 4), releaseLocal: make(chan struct{}), slack: make(chan struct{})}
	f := newFixture(t, p, python)
	f.withContext(t)
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	manual := state.Settings
	manual.AutoReply = false
	if err = f.e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, manual); err != nil {
		t.Fatal(err)
	}
	send := func(request, text, mode string, epoch int64) (host.Receipt, error) {
		return f.h.SendInput(ctx, host.InputRequest{RequestID: request, ConversationID: id, Text: text, Mode: mode, ResidentEpoch: epoch})
	}

	if _, err = send("first", "first local", host.ModeFollowUp, state.Epoch); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = send("stale", "stale epoch", host.ModeSteer, state.Epoch+1); !errors.Is(err, engine.ErrResidentOff) {
		t.Fatalf("steer of another epoch: %v", err)
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "voice", ConversationID: id, Text: "spoken", Voice: true}); !errors.Is(err, engine.ErrResidentOff) {
		t.Fatalf("voice input without the call's epoch: %v", err)
	}
	steer, err := send("steer", "also this", host.ModeSteer, state.Epoch)
	if err != nil || steer.Mode != host.ModeSteer {
		t.Fatalf("steer %+v %v", steer, err)
	}
	close(p.releaseLocal)
	first := waitWork(t, f.h, "first", "completed", "failed")
	steered := waitWork(t, f.h, "steer", "completed", "failed")
	if first.WorkStatus != "completed" || steered.WorkStatus != "completed" {
		t.Fatalf("first %+v steer %+v", first, steered)
	}
	runs, err := f.e.Store.RecentRuns(ctx, id, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("the steer must join the active run: %+v %v", runs, err)
	}
	run, err := f.e.Store.ResidentRun(ctx, runs[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Reply != "manual" || run.FinalTargetID != 0 || len(run.Inputs) != 2 {
		t.Fatalf("manual run %+v", run)
	}
	joined := run.Inputs[1]
	if joined.Audience != "local" || joined.InputKey != "task:"+steered.WorkID {
		t.Fatalf("steered input is not a direct local input: %+v", joined)
	}
	if len(run.Actions) != 1 || run.Actions[0].TargetMessageID != joined.MessageID || run.Actions[0].Audience != "local" {
		t.Fatalf("untargeted reply must answer the steered input: %+v", run.Actions)
	}
	tasksDB, err := sql.Open("sqlite", filepath.Join(f.home, "tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer tasksDB.Close()
	for _, work := range []string{first.WorkID, steered.WorkID} {
		var epoch int64
		if err = tasksDB.QueryRowContext(ctx, `SELECT epoch FROM work WHERE id=?`, work).Scan(&epoch); err != nil || epoch != state.Epoch {
			t.Fatalf("work %s epoch %d, want %d: %v", work, epoch, state.Epoch, err)
		}
	}

	slackAnswer := make(chan string, 1)
	go func() {
		answer, err := f.e.RespondInput(input.WithResidentEpoch(ctx, state.Epoch), id, "slack:T1:D1:1", "slack turn")
		if err != nil {
			slackAnswer <- err.Error()
			return
		}
		slackAnswer <- answer
	}()
	select {
	case <-p.started:
	case answer := <-slackAnswer:
		t.Fatalf("Slack turn ended before provider entry: %s", answer)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = send("local", "LOCAL marker", host.ModeSteer, state.Epoch); err != nil {
		t.Fatal(err)
	}
	close(p.slack)
	select {
	case answer := <-slackAnswer:
		if answer != "slack answer" {
			t.Fatalf("unexpected Slack result: %q", answer)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	local := waitWork(t, f.h, "local", "completed", "failed")
	if local.WorkStatus != "completed" {
		t.Fatalf("local %+v", local)
	}
	runs, err = f.e.Store.RecentRuns(ctx, id, 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf("the local steer must run as its own turn: %+v %v", runs, err)
	}
	for _, timing := range runs {
		if timing.RunID == run.RunID {
			continue
		}
		r, err := f.e.Store.ResidentRun(ctx, timing.RunID)
		if err != nil || len(r.Inputs) != 1 {
			t.Fatalf("run %+v %v", r, err)
		}
		if want := map[bool]string{true: "local", false: "slack"}[strings.HasPrefix(r.Inputs[0].InputKey, "task:")]; r.Inputs[0].Audience != want {
			t.Fatalf("input %+v", r.Inputs[0])
		}
	}
	if f.slack.count() != 0 {
		t.Fatalf("local input reached Slack: %+v", f.slack.sent)
	}
	named := localapi.ChannelRequestID("voice", "n1")
	if _, err = f.h.SendChannel(ctx, host.ChannelRequest{RequestID: named, ConversationID: id, Channel: "voice", ID: "n1", Sender: "peer", Trust: host.TrustPeer, Text: "from a channel named voice"}); err != nil {
		t.Fatalf("a channel named voice is not voice input: %v", err)
	}
	if work := waitWork(t, f.h, named, "completed", "failed"); work.WorkStatus != "completed" {
		t.Fatalf("channel %+v", work)
	}
}
