package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Exit codes of stead ask and stead events (docs/agent-api.md).
const (
	exitDone    = 0
	exitFailed  = 1
	exitUsage   = 2
	exitWorking = 4 // stead events without --follow: work is still going on
)

// exitError ends the process with code; err, when set, is printed first.
type exitError struct {
	code int
	err  error
}

func (e exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.err.Error()
}

func usageError(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return exitError{code: exitUsage, err: err}
}

const (
	// poll re-checks state when no event arrives (events are wake-ups only).
	poll = 5 * time.Second
	// answerRows is the snapshot page searched for the last answer (the server maximum).
	answerRows = 50
)

const askUsage = `Usage: stead ask [--name NAME | --conversation ID] [--cwd DIR] [--follow] [-v] [--json] MESSAGE|-
       stead ask --stop (--name NAME | --conversation ID)
       stead ask (--name NAME | --conversation ID) "/goal [pause|resume|clear]"

Sends MESSAGE (stdin with -) to a conversation of the running agent over its local socket.
--name reuses the conversation with that name, else creates it (in --cwd). Without --name or
--conversation a new conversation is created. When the conversation is working, the message is
steered into the running work. Without --follow it prints a receipt and exits 0.
--follow streams progress until the daemon reports the work of the conversation and all its
subagents finished; exit 0 DONE, 1 FAILED.
A MESSAGE that starts with /goal sets the rest as the goal: the agent keeps working until it is
reached. /goal alone shows the goal of a conversation; /goal pause, resume and clear act on it.
--stop stops the conversation (run, queued input, ordinary shells) and all its subagents.
See docs/agent-api.md.`

const eventsUsage = `Usage: stead events (--name NAME | --conversation ID) [--after CURSOR] [--follow] [-v] [--json]

Prints a conversation's progress after CURSOR (a history message id; default: from its last
answer, else from the newest page), then its state: DONE (exit 0), FAILED (1) or WORKING (4).
--follow streams until the work is finished like stead ask --follow. See docs/agent-api.md.`

type streamFlags struct {
	name, conversation string
	follow, verbose    bool
	json               bool
}

func (s *streamFlags) register(flags *flag.FlagSet) {
	selectorVar(flags, &s.name, "name", "conversation `name`")
	selectorVar(flags, &s.conversation, "conversation", "conversation `ID`")
	flags.BoolVar(&s.follow, "follow", false, "stream until the work is finished")
	flags.BoolVar(&s.verbose, "v", false, "also print tool calls and shells")
	flags.BoolVar(&s.json, "json", false, "print JSON lines")
}

// selectorVar defines a flag that selects a conversation and has a meaning of
// its own when it is left out. An empty value, such as an unset shell variable,
// is an error there: it must not start a new conversation or select another one.
func selectorVar(flags *flag.FlagSet, target *string, name, usage string) {
	flags.Func(name, usage, func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("it is empty; give a value or leave the flag out")
		}
		*target = value
		return nil
	})
}

// parseInterspersed parses flags placed before or after the positional arguments.
func parseInterspersed(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
}

func askCommand(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("ask", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), askUsage); flags.PrintDefaults() }
	home := flags.String("home", defaultHome(), "agent home")
	cwd := flags.String("cwd", "", "working directory of a new conversation")
	stop := flags.Bool("stop", false, "stop the conversation's current work instead of sending a message")
	var s streamFlags
	s.register(flags)
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return usageError(err)
	}
	if s.name != "" && s.conversation != "" {
		return usageError(errors.New("give at most one of --name and --conversation"))
	}
	if *stop {
		if len(positional) != 0 || s.name == s.conversation || s.follow {
			return usageError(errors.New("--stop takes --name or --conversation and no message or --follow"))
		}
		return stopCommand(ctx, *home, s, out)
	}
	if len(positional) != 1 {
		return usageError(errors.New("give one MESSAGE (or - for stdin)"))
	}
	text := positional[0]
	if text == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		return usageError(errors.New("empty message"))
	}
	goal, word, isGoal := localclient.ParseGoal(text)
	if isGoal && goal == "" {
		if s.name == s.conversation || s.follow {
			return usageError(errors.New("/goal without a text takes --name or --conversation of an existing conversation and no --follow"))
		}
		return goalCommandLine(ctx, *home, s, word, out)
	}
	if isGoal {
		text = goal
	}
	if *cwd != "" {
		if *cwd, err = filepath.Abs(*cwd); err != nil {
			return err
		}
	}
	ctx, cancel := followContext(ctx)
	defer cancel()
	f := &follower{home: *home, view: newView(out, "", s.verbose, s.json)}
	f.goal = isGoal
	o, err := f.ask(ctx, s, *cwd, text)
	switch {
	case err != nil && !s.follow:
		return err
	case err != nil:
		o = failure(followError(ctx, err))
	case !s.follow:
		return nil
	}
	return f.terminal(o)
}

// followContext ends on SIGINT, SIGTERM or SIGHUP, so a stopped follower still
// prints its final line and exits 1.
func followContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

func followError(ctx context.Context, err error) error {
	var apiErr *localclient.Error
	var exit exitError
	var write writeError
	switch {
	case ctx.Err() != nil:
		return errors.New("follower stopped by a signal; the work may continue (stead events)")
	case errors.As(err, &apiErr), errors.As(err, &exit), errors.As(err, &write):
		return err
	}
	return fmt.Errorf("daemon unavailable: %w", err)
}

// ask submits text and, with --follow, follows the work to its outcome.
func (f *follower) ask(ctx context.Context, s streamFlags, cwd, text string) (outcome, error) {
	client, agent, err := profileAPI(ctx, f.home)
	if err != nil {
		return outcome{}, err
	}
	defer client.Close()
	f.client, f.view.agent = client, agent
	if f.goal {
		// Before a conversation is created for it.
		if err = requireGoals(ctx, client); err != nil {
			return outcome{}, err
		}
	}
	f.request = requestID("ask")
	conv, err := askConversation(ctx, client, s, cwd, f.request)
	if err != nil {
		return outcome{}, err
	}
	f.conv = conv.ID
	newest, err := client.History(ctx, conv.ID, 0, 1)
	if err != nil {
		return outcome{}, err
	}
	f.view.cursor = newest.NewestID
	// Steer: a running run reads it at its next tool boundary; with no run it
	// runs as the next turn, and a Slack root takes it as a follow-up.
	submit := func() (localapi.Receipt, error) {
		return client.Submit(ctx, f.request, conv.ID, text, localapi.ModeSteer)
	}
	if f.goal {
		submit = func() (localapi.Receipt, error) {
			return client.SubmitGoal(ctx, f.request, conv.ID, text, localapi.ModeSteer, 0, "")
		}
	}
	receipt, err := submit()
	var apiErr *localclient.Error
	if errors.As(err, &apiErr) && apiErr.Details["reason"] == localapi.ReasonGoalActive {
		return outcome{}, fmt.Errorf("%w; clear it first: stead ask --conversation %s \"/goal clear\"", err, conv.ID)
	}
	if err != nil {
		return outcome{}, fmt.Errorf("submit (request %s): %w", f.request, err)
	}
	f.view.emit(event{Type: "receipt", ID: conv.ID, Name: conv.Name, CWD: conv.CWD, RequestID: f.request, WorkID: receipt.WorkID, Mode: receipt.Mode, Status: receipt.WorkStatus},
		"accepted: conversation %s name %q cwd %s mode %s cursor %d", conv.ID, conv.Name, conv.CWD, receipt.Mode, f.view.cursor)
	if err = f.view.err; err != nil {
		return outcome{}, err
	}
	if !s.follow {
		return outcome{}, nil
	}
	return f.follow(ctx)
}

// goalCommandLine shows the goal of an existing conversation, or acts on it.
func goalCommandLine(ctx context.Context, home string, s streamFlags, word localclient.GoalWord, out io.Writer) error {
	client, _, err := profileAPI(ctx, home)
	if err != nil {
		return err
	}
	defer client.Close()
	if err = requireGoals(ctx, client); err != nil {
		return err
	}
	id, err := existingConversation(ctx, client, s)
	if err != nil {
		return err
	}
	snapshot, err := client.Snapshot(ctx, id, 1)
	if err != nil {
		return err
	}
	if goal := snapshot.Conversation.Goal; word != localclient.GoalShow {
		if goal == nil || goal.State == localapi.GoalReached {
			return fmt.Errorf("there is no goal to %s in this conversation", word)
		}
		if _, err = client.GoalCommand(ctx, requestID("goal"), word.Command(), id, goal.ID); err != nil {
			return err
		}
		if snapshot, err = client.Snapshot(ctx, id, 1); err != nil {
			return err
		}
	}
	goal := snapshot.Conversation.Goal
	if s.json {
		return json.NewEncoder(out).Encode(struct {
			ConversationID string         `json:"conversation_id"`
			Goal           *localapi.Goal `json:"goal"`
		}{id, goal})
	}
	if word == localclient.GoalClear {
		_, err = fmt.Fprintln(out, "goal cleared")
	} else {
		_, err = fmt.Fprintln(out, localclient.DescribeGoal(goal))
	}
	return err
}

func requireGoals(ctx context.Context, client *localclient.Client) error {
	info, err := client.Info(ctx)
	if err == nil && !slices.Contains(info.Capabilities, "goal") {
		err = errors.New("the running Stead cannot set goals yet; restart it after the update")
	}
	return err
}

func existingConversation(ctx context.Context, client *localclient.Client, s streamFlags) (string, error) {
	if s.conversation != "" {
		return s.conversation, nil
	}
	found, ok, err := conversationByName(ctx, client, s.name)
	if err == nil && !ok {
		err = fmt.Errorf("no conversation named %q", s.name)
	}
	return found.ID, err
}

// stopCommand stops the conversation's unfinished work and that of its
// subagents at any depth in one daemon operation (conversation.stop with
// scope subtree). A settled task is left unchanged: "nothing to stop".
// Persistent shells survive. A partial failure exits 1.
func stopCommand(ctx context.Context, home string, s streamFlags, out io.Writer) error {
	client, _, err := profileAPI(ctx, home)
	if err != nil {
		return err
	}
	defer client.Close()
	conv, err := existingConversation(ctx, client, s)
	if err != nil {
		return err
	}
	receipt, err := client.StopSubtree(ctx, requestID("stop"), conv)
	var apiErr *localclient.Error
	switch {
	case errors.As(err, &apiErr) && apiErr.Details["reason"] == "changing":
		return errors.New("stop: state changing, retry (nothing was stopped)")
	case err != nil:
		return err
	case len(receipt.Scope) == 0 && receipt.Detail == "":
		_, err = fmt.Fprintln(out, "nothing to stop")
		return err
	}
	if _, err = fmt.Fprintf(out, "stopped: %s\n", strings.Join(receipt.Scope, ", ")); err != nil {
		return err
	}
	if receipt.Detail != "" {
		return errors.New(receipt.Detail)
	}
	return nil
}

// askConversation resolves --conversation or --name, or creates a
// conversation. A reused conversation must work in cwd when cwd is given.
func askConversation(ctx context.Context, client *localclient.Client, s streamFlags, cwd, request string) (localapi.Conversation, error) {
	conv, err := reuseConversation(ctx, client, s, cwd, request)
	if err == nil && cwd != "" && !sameDir(conv.CWD, cwd) {
		err = fmt.Errorf("conversation %q works in %s, not %s", conv.Name, conv.CWD, cwd)
	}
	return conv, err
}

func reuseConversation(ctx context.Context, client *localclient.Client, s streamFlags, cwd, request string) (localapi.Conversation, error) {
	if s.conversation != "" {
		snapshot, err := client.Snapshot(ctx, s.conversation, 1)
		return snapshot.Conversation, err
	}
	name := s.name
	if name == "" {
		name = request
	} else if conv, found, err := conversationByName(ctx, client, name); err != nil || found {
		return conv, err
	}
	receipt, err := client.CreateConversation(ctx, request+"-create", localapi.CreateConversationPayload{Name: name, CWD: cwd})
	var apiErr *localclient.Error
	if errors.As(err, &apiErr) && apiErr.Status == 409 && s.name != "" {
		// Another caller created the same name since the lookup.
		conv, found, err := conversationByName(ctx, client, name)
		if err == nil && !found {
			err = fmt.Errorf("conversation %q: %w", name, apiErr)
		}
		return conv, err
	}
	if err != nil {
		return localapi.Conversation{}, err
	}
	snapshot, err := client.Snapshot(ctx, receipt.ConversationID, 1)
	return snapshot.Conversation, err
}

// sameDir compares two directories after resolving symlinks; the daemon
// stores a conversation's directory resolved.
func sameDir(a, b string) bool {
	resolve := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	return resolve(a) == resolve(b)
}

func conversationByName(ctx context.Context, client *localclient.Client, name string) (localapi.Conversation, bool, error) {
	cursor := ""
	for {
		page, err := client.Conversations(ctx, "", answerRows, cursor)
		if err != nil {
			return localapi.Conversation{}, false, err
		}
		for _, conv := range page.Conversations {
			if conv.Name == name {
				return conv, true, nil
			}
		}
		if page.NextCursor == "" {
			return localapi.Conversation{}, false, nil
		}
		cursor = page.NextCursor
	}
}

func eventsCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("events", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), eventsUsage); flags.PrintDefaults() }
	home := flags.String("home", defaultHome(), "agent home")
	after := flags.Int64("after", -1, "history cursor (message id) to print after")
	var s streamFlags
	s.register(flags)
	if err := flags.Parse(args); err != nil {
		return usageError(err)
	}
	if flags.NArg() != 0 || (s.name == "") == (s.conversation == "") {
		return usageError(errors.New("give exactly one of --name and --conversation and no arguments"))
	}
	ctx, cancel := followContext(ctx)
	defer cancel()
	f := &follower{home: *home, conv: s.conversation, view: newView(out, "", s.verbose, s.json)}
	o, err := f.events(ctx, s, *after)
	if err != nil {
		if !s.follow {
			return err
		}
		o = failure(followError(ctx, err))
	}
	return f.terminal(o)
}

// events prints the rows after the cursor and the state; with --follow it
// follows the work to its outcome.
func (f *follower) events(ctx context.Context, s streamFlags, after int64) (outcome, error) {
	client, agent, err := profileAPI(ctx, f.home)
	if err != nil {
		return outcome{}, err
	}
	defer client.Close()
	f.client, f.view.agent = client, agent
	if s.name != "" {
		found, ok, err := conversationByName(ctx, client, s.name)
		if err != nil {
			return outcome{}, err
		}
		if !ok {
			return outcome{}, fmt.Errorf("no conversation named %q", s.name)
		}
		f.conv = found.ID
	}
	f.view.cursor = after
	if after < 0 {
		snapshot, err := client.Snapshot(ctx, f.conv, answerRows)
		if err != nil {
			return outcome{}, err
		}
		f.view.cursor = 0
		if row, ok := lastAnswer(snapshot.Rows); ok {
			f.view.cursor = row.ID - 1
		} else if len(snapshot.Rows) > 0 {
			f.view.cursor = snapshot.Rows[0].ID - 1
		}
	}
	if s.follow {
		return f.follow(ctx)
	}
	settled, err := f.sync(ctx)
	if err != nil || !settled {
		return outcome{State: "working"}, err
	}
	o, settled, err := f.outcome(ctx)
	if err == nil && !settled {
		o = outcome{State: "working"}
	}
	return o, err
}

// follower prints a conversation's durable history after a cursor and the
// live state of its run, subagents and shells, until the daemon reports the
// conversation's whole subtree settled (localapi.Settlement).
type follower struct {
	client   *localclient.Client
	conv     string
	home     string
	request  string // this call's input.submit, "" for stead events
	view     *view
	children map[string]string // child id -> last printed phase
	shells   map[string]bool   // shell id -> running
	state    string
	goal     bool // the message sets the goal of the conversation
}

// follow streams until the subtree is settled and returns the outcome.
func (f *follower) follow(ctx context.Context) (outcome, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := f.client.Subscribe(ctx, f.conv)
	for {
		settled, err := f.sync(ctx)
		if err != nil {
			return outcome{}, err
		}
		if settled {
			o, settled, err := f.outcome(ctx)
			if err != nil || settled {
				return o, err
			}
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return outcome{}, ctx.Err()
		case <-updates:
		case <-timer.C:
		}
		timer.Stop()
		for len(updates) > 0 {
			<-updates
		}
	}
}

// sync prints new history rows and state changes and reports whether the
// daemon reports the subtree settled.
func (f *follower) sync(ctx context.Context) (bool, error) {
	if err := f.history(ctx); err != nil {
		return false, err
	}
	work, err := f.client.Work(ctx, f.conv)
	if err != nil {
		return false, err
	}
	shells, err := f.client.Shells(ctx, f.conv)
	if err != nil {
		return false, err
	}
	f.diffChildren(work.Agents)
	f.diffShells(shells.Shells)
	settlement, err := f.client.Settled(ctx, f.conv)
	if err != nil {
		return false, err
	}
	state := "idle"
	if !settlement.Settled {
		state = "working (" + strings.Join(settlement.Reasons, ", ") + ")"
	}
	if state != f.state {
		f.state = state
		f.view.verbose(event{Type: "status", State: state}, "status: %s", state)
	}
	return settlement.Settled, f.view.err
}

// history prints every history row after the cursor. The cursor after a row
// is the largest message id below which every message has been printed: a
// step consumes its call and its later result, so a row's cursor never passes
// the next row's first message. A reattach after any printed cursor thus
// neither repeats nor skips a row.
func (f *follower) history(ctx context.Context) error {
	for {
		page, err := f.client.HistoryAfter(ctx, f.conv, max(f.view.cursor, 0), 0)
		if err != nil {
			return err
		}
		consumed := f.view.cursor
		for i, row := range page.Rows {
			if err = f.complete(ctx, &row); err != nil {
				return err
			}
			consumed = max(consumed, row.ID)
			if row.Step != nil {
				consumed = max(consumed, row.Step.ResultMessageID)
			}
			cursor := max(consumed, page.NewestID)
			if i+1 < len(page.Rows) {
				cursor = min(consumed, page.Rows[i+1].ID-1)
			}
			f.view.cursor = max(f.view.cursor, cursor)
			f.view.row(row)
		}
		f.view.cursor = max(f.view.cursor, page.NewestID)
		if !page.HasMore {
			return f.view.err
		}
	}
}

// complete replaces a transcript-bounded assistant text with the full stored
// text (GET …/messages/{id}/content).
func (f *follower) complete(ctx context.Context, row *localapi.Row) error {
	if row.Kind != localapi.RowAssistant || row.Text == nil || !row.Text.Truncated {
		return nil
	}
	var text strings.Builder
	for offset := 0; ; {
		page, err := f.client.Content(ctx, f.conv, row.ID, localapi.ContentText, offset, 0)
		if err != nil {
			return err
		}
		text.WriteString(page.Text)
		if page.NextOffset == nil {
			break
		}
		offset = *page.NextOffset
	}
	row.Text = &localapi.BoundedText{Text: text.String(), Bytes: text.Len()}
	return nil
}

// diffChildren prints "child NAME started", "child NAME done" or "child NAME
// <status>: error" when a subagent changes phase; at the first call only
// subagents still working (started or waiting).
func (f *follower) diffChildren(agents []localapi.WorkAgent) {
	first := f.children == nil
	if first {
		f.children = map[string]string{}
	}
	for _, agent := range agents {
		phase := agent.Status
		switch agent.Status {
		case "pending", "running":
			phase = "started"
		case "completed":
			phase = "done"
		}
		previous, seen := f.children[agent.ID]
		f.children[agent.ID] = phase
		if (seen && previous == phase) || (first && phase != "started" && phase != "waiting") {
			continue
		}
		detail := ""
		if agent.Error != nil && phase != "done" && phase != "started" {
			detail = ": " + firstLine(agent.Error.Text, 200)
		}
		f.view.emit(event{Type: "child", ID: agent.ID, Name: agent.Name, Status: agent.Status}, "child %s %s%s", agent.Name, phase, detail)
	}
}

func (f *follower) diffShells(shells []localapi.Shell) {
	first := f.shells == nil
	if first {
		f.shells = map[string]bool{}
	}
	for _, shell := range shells {
		was, seen := f.shells[shell.ID]
		f.shells[shell.ID] = shell.Running
		if (seen && was == shell.Running) || (!seen && first && !shell.Running) {
			continue
		}
		command := firstLine(shell.Command, 120)
		if shell.Running {
			f.view.verbose(event{Type: "shell", ID: shell.ID, Status: shell.Status, Text: command}, "shell: started %s", command)
			continue
		}
		status := shell.Status
		if shell.ExitCode != nil {
			status = fmt.Sprintf("exit %d", *shell.ExitCode)
		}
		f.view.verbose(event{Type: "shell", ID: shell.ID, Status: shell.Status, ExitCode: shell.ExitCode, Text: command}, "shell: %s %s", status, command)
	}
}

// outcome is how a follow ended: State done, failed or working.
type outcome struct {
	State, Reason, Answer string
}

func failure(err error) outcome {
	return outcome{State: "failed", Reason: err.Error()}
}

// outcome reads the end state once the subtree is settled: every history
// row up to the settled observation's newest message is printed first (the
// final answer included), then stopped, the newest run, this call's input and
// the last answer decide. settled is false when anything changed meanwhile;
// the follow then goes on.
func (f *follower) outcome(ctx context.Context) (o outcome, settled bool, err error) {
	settlement, err := f.client.Settled(ctx, f.conv)
	if err != nil || !settlement.Settled {
		return outcome{}, false, err
	}
	if err = f.history(ctx); err != nil || f.view.cursor < settlement.HighWater {
		return outcome{}, false, err
	}
	snapshot, err := f.client.Snapshot(ctx, f.conv, answerRows)
	if err != nil {
		return outcome{}, false, err
	}
	o = outcome{State: "done"}
	if row, ok := lastAnswer(snapshot.Rows); ok {
		if err = f.complete(ctx, &row); err != nil {
			return outcome{}, false, err
		}
		o.Answer = row.Text.Text
	}
	run := settlement.LastRun
	switch {
	case settlement.Stopped:
		o.State, o.Reason = "failed", "stopped"
	case run != nil && run.Status != "completed":
		o.State, o.Reason = "failed", "last run "+run.Status
		if settlement.LastWorkError != "" {
			o.Reason += ": " + settlement.LastWorkError
		}
	case f.request != "":
		receipt, err := f.client.Receipt(ctx, f.request)
		if err != nil {
			return outcome{}, false, err
		}
		if receipt.WorkStatus != "completed" {
			o.State, o.Reason = "failed", "input "+receipt.WorkStatus
			if receipt.Detail != "" {
				o.Reason += ": " + receipt.Detail
			}
		}
	}
	// Nothing may have happened since: same newest message, run and stop state.
	again, err := f.client.Settled(ctx, f.conv)
	if err != nil {
		return outcome{}, false, err
	}
	same := again.Settled && again.HighWater == settlement.HighWater && again.Stopped == settlement.Stopped &&
		(run == nil) == (again.LastRun == nil) && (run == nil || run.ID == again.LastRun.ID && run.Status == again.LastRun.Status)
	return o, same, nil
}

// terminal prints the final lines of o and returns the exit status.
func (f *follower) terminal(o outcome) error {
	final, code := "DONE", exitDone
	switch o.State {
	case "failed":
		final, code = "FAILED: "+oneLine(o.Reason), exitFailed
	case "working":
		final, code = "WORKING", exitWorking
	}
	f.view.end(event{State: o.State, Reason: o.Reason, Answer: o.Answer}, final)
	if f.view.err != nil {
		return exitError{code: exitFailed, err: f.view.err}
	}
	if code == exitDone {
		return nil
	}
	return exitError{code: code}
}

// lastAnswer is the newest assistant row with text.
func lastAnswer(rows []localapi.Row) (localapi.Row, bool) {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Kind == localapi.RowAssistant && rows[i].Text != nil && strings.TrimSpace(rows[i].Text.Text) != "" {
			return rows[i], true
		}
	}
	return localapi.Row{}, false
}

// oneLine escapes line breaks so a final line stays one line.
func oneLine(text string) string {
	return strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(text)
}

func firstLine(text string, limit int) string {
	line, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if len(line) > limit {
		line = line[:limit] + "…"
	} else if rest != "" {
		line += " …"
	}
	return line
}

// event is one JSON line; Type decides which fields are set.
type event struct {
	Type      string    `json:"type"`
	Time      time.Time `json:"time"`
	Cursor    int64     `json:"cursor"`
	ID        string    `json:"id,omitempty"`
	Name      string    `json:"name,omitempty"`
	CWD       string    `json:"cwd,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	WorkID    string    `json:"work_id,omitempty"`
	Mode      string    `json:"mode,omitempty"`
	Source    string    `json:"source,omitempty"`
	State     string    `json:"state,omitempty"`
	Status    string    `json:"status,omitempty"`
	Duplicate bool      `json:"duplicate,omitempty"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	Text      string    `json:"text,omitempty"`
	Error     string    `json:"error,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Answer    string    `json:"answer,omitempty"`
}

// writeError is a failure to write the output, the caller's only record.
type writeError struct{ error }

func (e writeError) Error() string { return "writing output: " + e.error.Error() }

type view struct {
	out       io.Writer
	agent     string // line label of the agent's text: its profile id
	verboseOn bool
	json      bool
	cursor    int64
	steps     map[string]bool // tool call ids already printed
	err       error           // first write error; output is the caller's record
}

func newView(out io.Writer, agent string, verbose, asJSON bool) *view {
	return &view{out: out, agent: agent, verboseOn: verbose, json: asJSON, steps: map[string]bool{}}
}

// emit prints e as one JSON line, or the formatted line prefixed with the
// local time of e. JSON text defaults to the plain line.
func (v *view) emit(e event, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Cursor = max(v.cursor, 0)
	if v.json {
		if e.Text == "" {
			e.Text = line
		}
		e.Time = e.Time.UTC()
		data, _ := json.Marshal(e)
		line = string(data)
	} else {
		line = "[" + e.Time.Local().Format(time.TimeOnly) + "] " + line
	}
	if _, err := fmt.Fprintln(v.out, line); err != nil && v.err == nil {
		v.err = writeError{err}
	}
}

func (v *view) verbose(e event, format string, args ...any) {
	if v.verboseOn {
		v.emit(e, format, args...)
	}
}

// end prints the cursor to resume after and the final line.
func (v *view) end(e event, final string) {
	e.Type = "end"
	if !v.json {
		v.emit(e, "cursor: %d", max(v.cursor, 0))
	}
	v.emit(e, "%s", final)
}

// row prints one history row.
func (v *view) row(row localapi.Row) {
	e := event{ID: fmt.Sprint(row.ID)}
	if row.CreatedAt != nil {
		e.Time = *row.CreatedAt
	}
	switch row.Kind {
	case localapi.RowAssistant:
		if row.Text == nil || strings.TrimSpace(row.Text.Text) == "" {
			return
		}
		e.Type, e.Text = "agent", row.Text.Text
		v.emit(e, "%s: %s", v.agent, strings.ReplaceAll(strings.TrimSpace(row.Text.Text), "\n", "\n  "))
	case localapi.RowUser:
		if row.Text == nil {
			return
		}
		e.Text = row.Text.Text
		if row.Source == nil || row.Source.Kind == "owner" {
			e.Type = "input"
			v.verbose(e, "input: %s", firstLine(row.Text.Text, 200))
			return
		}
		e.Type, e.Source = "event", row.Source.Kind
		v.verbose(e, "event: %s", firstLine(row.Text.Text, 200))
	case localapi.RowStep:
		step := row.Step
		done := step.Status != localapi.StepRunning
		if v.steps[step.CallID] && !(done && step.Status != localapi.StepOK) {
			return
		}
		v.steps[step.CallID] = true
		e.Type, e.ID, e.Status = "tool", step.CallID, step.Status
		line := "tool: " + firstLine(step.Code.Text, 120)
		if done && step.Status != localapi.StepOK {
			if step.Error != nil {
				e.Error = firstLine(step.Error.Text, 200)
			}
			line += " -> " + step.Status
			if e.Error != "" {
				line += ": " + e.Error
			}
		}
		v.verbose(e, "%s", line)
	}
}
