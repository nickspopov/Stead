package tasks_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

const parentThread = "synthetic:parent-thread"

type scriptedModel func(last string) string

func (m scriptedModel) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	return provider.Result{Text: m(r.Messages[len(r.Messages)-1].Text)}, nil
}

type observerFunc func(engine.Event)

func (f observerFunc) Observe(e engine.Event) { f(e) }

// steerHost is the real engine, store and task service on synthetic databases.
type steerHost struct {
	t           *testing.T
	e           *engine.Engine
	state, work string
}

func openSteerHost(t *testing.T, state, work string, model scriptedModel) *steerHost {
	t.Helper()
	db, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.RecoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &engine.Engine{Store: db, Config: engine.Config{Provider: "default", Model: "synthetic", Thinking: "medium"}, Provider: model}
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	h := &steerHost{t: t, e: e, state: state, work: work}
	resolve := func(ctx context.Context, conversation string) (string, error) {
		if _, child, err := e.Tasks.Parent(ctx, conversation); err != nil || child {
			return "", err
		}
		return parentThread, nil
	}
	if e.Tasks, err = tasks.Open(tasks.Config{Path: work, Engine: e, Workers: 1, PollInterval: time.Millisecond, DeleteConversation: e.DeleteAgentConversation, ResolveDestination: resolve}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.close)
	return h
}

func (h *steerHost) close() { _ = h.e.Tasks.Close(); _ = h.e.Close(); _ = h.e.Store.Close() }

func (h *steerHost) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *steerHost) exec(query string, args ...any) {
	h.t.Helper()
	_, err := h.e.Tasks.DB().Exec(query, args...)
	h.must(err)
}

func (h *steerHost) text(query string, args ...any) string {
	h.t.Helper()
	var out sql.NullString
	h.must(h.e.Tasks.DB().QueryRow(query, args...).Scan(&out))
	return out.String
}

func (h *steerHost) copyState(path string) {
	h.t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.state)
	h.must(err)
	defer db.Close()
	_, err = db.Exec(`VACUUM INTO ?`, path)
	h.must(err)
}

// wait admits n steered inputs of another conversation that stay pending.
func (h *steerHost) wait(n int, createdNS int64) {
	h.t.Helper()
	h.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,available_ns,delivery_mode) SELECT printf('waiting-%d-%04d',?,i),'waiting','','pending',0,?,9e18,'steer' FROM n`, n, createdNS, createdNS)
}

// drain runs all queued work as one worker does.
func (h *steerHost) drain() {
	h.t.Helper()
	for {
		run, err := h.e.Tasks.Claim(context.Background())
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		h.must(err)
		run(context.Background())
	}
}

func (h *steerHost) settled() bool {
	h.t.Helper()
	return h.text(`SELECT NOT EXISTS (SELECT 1 FROM work WHERE conversation_id<>'waiting' AND status NOT IN ('completed','failed','interrupted','cancelled') OR (notify_parent<>0 AND notified=0 AND status<>'cancelled'))`) == "1"
}

// settle repeats step until no work is open and no notice is owed.
func (h *steerHost) settle(step func()) {
	h.t.Helper()
	h.await("work did not settle", func() bool {
		if h.settled() {
			return true
		}
		step()
		return false
	})
}

func (h *steerHost) await(what string, ok func() bool) {
	h.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatalf("%s: %s", what, h.text(`SELECT group_concat(substr(prompt,1,8)||' '||status,' | ') FROM work WHERE conversation_id<>'waiting'`))
		}
	}
}

func (h *steerHost) schedule() {
	h.t.Helper()
	h.must(h.e.Tasks.ReconcileSteering(context.Background()))
	h.must(h.e.Tasks.NotifyParents(context.Background()))
	h.drain()
}

// restart opens the databases in a new host and lets its own scheduler and
// workers finish what is left.
func (h *steerHost) restart(state, work string, model scriptedModel) *steerHost {
	h.t.Helper()
	h.close()
	next := openSteerHost(h.t, state, work, model)
	next.exec(`DROP TRIGGER IF EXISTS refuse`)
	next.must(next.e.Tasks.Start(context.Background()))
	next.settle(func() {})
	return next
}

const refuseAdoption = `CREATE TRIGGER refuse BEFORE UPDATE ON work WHEN NEW.status='awaiting_response' BEGIN SELECT RAISE(ABORT,'synthetic refusal'); END`

// steerCase has two idle children A and B of root. A's next turn runs on the
// message sent with primary; onPrimary runs inside that turn, before its end
// steers what was sent to A meanwhile.
type steerCase struct {
	*steerHost
	root, a, b            string
	primary               tasks.Admission
	onPrimary, onQuestion func()
	runs                  map[string]int
}

func newSteerCase(t *testing.T) *steerCase {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	c := &steerCase{onPrimary: func() {}, onQuestion: func() {}, runs: map[string]int{}}
	c.steerHost = openSteerHost(t, filepath.Join(dir, "state.sqlite"), filepath.Join(dir, "tasks.sqlite"), c.model)
	var err error
	c.root, err = c.e.StartConversation(ctx)
	c.must(err)
	for name, id := range map[string]*string{"A": &c.a, "B": &c.b} {
		child, err := c.e.Tasks.Spawn(ctx, c.root, name, "kickoff")
		c.must(err)
		*id = child.ID
	}
	c.schedule()
	c.settle(c.schedule)
	return c
}

func (c *steerCase) model(last string) string {
	word := strings.Fields(last)[0]
	c.runs[word]++
	switch word {
	case "primary":
		c.onPrimary()
	case "question":
		c.onQuestion()
	}
	return "ok"
}

// send admits a message to A that continues request.
func (c *steerCase) send(sender, text, request string) tasks.Admission {
	c.t.Helper()
	sent, err := c.e.Tasks.Send(context.Background(), sender, c.a, text, text)
	c.must(err)
	c.exec(`UPDATE work SET source=json_set(source,'$.origin_request_id',?) WHERE id=?`, request, sent.ID)
	return sent
}

// turn runs A's turn on a primary message from sender.
func (c *steerCase) turn(ctx context.Context, sender string) {
	c.t.Helper()
	c.primary = c.send(sender, "primary message", "request-1")
	run, err := c.e.Tasks.Claim(ctx)
	c.must(err)
	run(ctx)
}

func (c *steerCase) reopen(state, work string) { c.steerHost = c.restart(state, work, c.model) }

func (c *steerCase) stored(input tasks.Admission) {
	c.t.Helper()
	if receipt, _, err := c.e.InputReceipt(context.Background(), "task:"+input.ID); err != nil || receipt == "unknown" {
		c.t.Fatalf("the engine did not store the input: %s %v", receipt, err)
	}
}

type parentNotice struct{ Work, Destination, Label, Origin string }

// notices lists what the parent heard from A since the primary message.
func (c *steerCase) notices() []parentNotice {
	c.t.Helper()
	rows, err := c.e.Tasks.DB().Query(`SELECT dedup_key,destination,prompt,source FROM work WHERE conversation_id=? AND sender_id=? AND created_ns>(SELECT created_ns FROM work WHERE id=?) ORDER BY created_ns`, c.root, c.a, c.primary.ID)
	c.must(err)
	defer rows.Close()
	got := []parentNotice{}
	for rows.Next() {
		var n parentNotice
		var prompt, raw string
		var source store.Source
		c.must(rows.Scan(&n.Work, &n.Destination, &prompt, &raw))
		c.must(json.Unmarshal([]byte(raw), &source))
		n.Work = strings.TrimPrefix(n.Work, "completion:")
		n.Label, _, _ = strings.Cut(prompt, "\n")
		n.Origin = source.OriginRequestID
		if source.Kind != "subagent" || source.ID != c.a {
			c.t.Errorf("notice source %+v", source)
		}
		got = append(got, n)
	}
	c.must(rows.Err())
	return got
}

func (c *steerCase) wantNotices(want ...parentNotice) {
	c.t.Helper()
	if got := c.notices(); !slices.Equal(got, want) {
		c.t.Errorf("parent notices %+v, want %+v", got, want)
	}
}

// A child's turn on a "primary" message absorbs its parent's question. The
// engine stores the question before the task transaction that hands the turn
// the duty to notify the parent; that transaction may be lost. The outcome must
// be the one of the committed transaction: one notice, from the turn that
// absorbed the question, and no second run of the question.
func TestLostSteeringCommitNotifiesParentOnce(t *testing.T) {
	for _, loss := range []string{
		"none", "crash", "shutdown", "refused, scheduler first", "refused, worker first", "refused repeatedly",
		"refused until a restart", "refused, claimed by an earlier release", "refused, owner stop",
	} {
		for _, primary := range []string{"sibling", "deleted sibling", "parent"} {
			t.Run(loss+"/"+primary, func(t *testing.T) { testLostSteeringCommit(t, loss, primary) })
		}
	}
}

func testLostSteeringCommit(t *testing.T, loss, primarySender string) {
	c := newSteerCase(t)
	crashState, crashWork := filepath.Join(t.TempDir(), "state.sqlite"), filepath.Join(t.TempDir(), "tasks.sqlite")
	sender := c.b
	if primarySender == "parent" {
		sender = c.root
	}
	worker, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	var question tasks.Admission
	c.onPrimary = func() {
		question = c.send(c.root, "question", "request-2")
		if primarySender == "deleted sibling" {
			c.must(c.e.Tasks.Delete(worker, c.root, c.b))
		}
		switch {
		case loss == "crash":
			// The engine commits first: this tasks.sqlite with the state.sqlite
			// copied below is what a process lost between the commits leaves.
			c.exec(`VACUUM INTO ?`, crashWork)
			c.onQuestion = func() { c.copyState(crashState) }
		case loss == "shutdown":
			c.e.Observer = observerFunc(func(e engine.Event) {
				if e.Kind == engine.EventMessageAppended && e.ConversationID == c.a && e.Role == "user" {
					stopWorker()
				}
			})
		case strings.HasPrefix(loss, "refused"):
			c.exec(refuseAdoption)
		}
	}
	c.turn(worker, sender)
	c.stored(question)

	allow := func() { c.exec(`DROP TRIGGER refuse`) }
	switch loss {
	case "crash":
		c.reopen(crashState, crashWork)
	case "shutdown", "refused until a restart":
		c.reopen(c.state, c.work)
	case "refused, worker first":
		allow()
		c.drain()
	case "refused repeatedly":
		for range 3 {
			_ = c.e.Tasks.ReconcileSteering(worker)
			c.must(c.e.Tasks.NotifyParents(worker))
			c.drain()
		}
		allow()
	case "refused, claimed by an earlier release":
		// Earlier releases ended the turn alone and let a worker claim the question.
		c.exec(`UPDATE work SET status='failed',finished_ns=created_ns WHERE id=?`, c.primary.ID)
		c.exec(`UPDATE work SET status='running' WHERE id=?`, question.ID)
		c.reopen(c.state, c.work)
	case "refused, owner stop":
		c.must(c.e.Cancel(c.a))
		allow()
	case "refused, scheduler first":
		allow()
	}
	c.settle(c.schedule)

	check := func() {
		t.Helper()
		if loss == "refused, owner stop" {
			c.wantNotices()
		} else {
			c.wantNotices(parentNotice{c.primary.ID, parentThread, "[subagent-done A]", ""})
		}
		if delivery := c.text(`SELECT delivery_status FROM work WHERE id=?`, question.ID); delivery != "" {
			t.Errorf("the question has a delivery of its own: %q", delivery)
		}
		questions := 0
		if loss == "none" || loss == "crash" {
			questions = 1 // elsewhere the lost commit ended the turn
		}
		if c.runs["primary"] != 1 || c.runs["question"] != questions {
			t.Errorf("model runs %v, want the question %d times", c.runs, questions)
		}
	}
	check()
	c.reopen(c.state, c.work)
	check()
}

func TestLostSteeringCommitOfSeveralQuestions(t *testing.T) {
	for _, loss := range []string{"none", "crash", "refused"} {
		t.Run(loss, func(t *testing.T) {
			c := newSteerCase(t)
			crashState, crashWork := filepath.Join(t.TempDir(), "state.sqlite"), filepath.Join(t.TempDir(), "tasks.sqlite")
			var first, second tasks.Admission
			c.onPrimary = func() {
				first, second = c.send(c.root, "question", "request-1"), c.send(c.root, "question two", "request-1")
				switch loss {
				case "crash":
					c.exec(`VACUUM INTO ?`, crashWork)
					c.onQuestion = func() { c.copyState(crashState) }
				case "refused":
					c.exec(refuseAdoption)
				}
			}
			c.turn(context.Background(), c.b)
			c.stored(first)
			want := []parentNotice{{c.primary.ID, parentThread, "[subagent-done A]", "request-1"}}
			switch loss {
			case "crash":
				c.reopen(crashState, crashWork)
			case "refused":
				// The refusal of the first ended the turn before it took the second.
				c.exec(`DROP TRIGGER refuse`)
				want = append(want, parentNotice{second.ID, parentThread, "[subagent-done A]", "request-1"})
			}
			c.settle(c.schedule)
			c.stored(second)
			c.wantNotices(want...)
			if c.runs["primary"] != 1 || c.runs["question"] != 1 {
				t.Errorf("model runs %v, want one with a question", c.runs)
			}
		})
	}
}

func TestLostMessageOfDeletedSenderStillMixesTheTurn(t *testing.T) {
	c := newSteerCase(t)
	var message tasks.Admission
	c.onPrimary = func() {
		message = c.send(c.b, "question of the sibling", "request-2")
		c.exec(refuseAdoption)
	}
	c.turn(context.Background(), c.root)
	c.stored(message)
	c.exec(`DROP TRIGGER refuse`)
	c.must(c.e.Tasks.Delete(context.Background(), c.root, c.b))
	c.settle(c.schedule)
	c.wantNotices(parentNotice{c.primary.ID, parentThread, "[subagent-done A]", ""})
	if c.runs["question"] != 0 {
		t.Error("the message ran again")
	}
}

func TestRefusedAdoptionHoldsOnlyItsConversation(t *testing.T) {
	ctx := context.Background()
	c := newSteerCase(t)
	c.onPrimary = func() {
		c.send(c.root, "question", "request-2")
		c.exec(refuseAdoption)
	}
	c.turn(ctx, c.b) // returns: the worker is free
	other, err := c.e.Tasks.Spawn(ctx, c.root, "C", "unrelated")
	c.must(err)
	for range 3 {
		if err := c.e.Tasks.ReconcileSteering(ctx); err == nil || !strings.Contains(err.Error(), c.primary.ID) {
			t.Fatalf("refusal not reported with its work: %v", err)
		}
		c.must(c.e.Tasks.NotifyParents(ctx))
		c.drain()
	}
	if status := c.text(`SELECT status FROM work WHERE conversation_id=?`, other.ID); status != "completed" {
		t.Errorf("unrelated work is %s", status)
	}
	if n := c.e.Tasks.Unsettled(); n != 1 {
		t.Errorf("%d turns wait, want 1", n)
	}
	c.wantNotices()
	c.must(c.e.Tasks.Delete(ctx, c.root, c.a))
	c.must(c.e.Tasks.ReconcileSteering(ctx))
	if n := c.e.Tasks.Unsettled(); n != 0 {
		t.Errorf("%d turns wait for deleted work", n)
	}
}

// The rows before the question fill reconciliation pages and share one
// creation time; every start must still reach the question before it settles
// the turn that took it.
func TestStartReachesLostQuestionBehindFullPages(t *testing.T) {
	for _, waiting := range []int{254, 255, 256, 600} {
		t.Run(strconv.Itoa(waiting), func(t *testing.T) {
			c := newSteerCase(t)
			c.wait(waiting, 1)
			c.onPrimary = func() {
				c.send(c.root, "question", "request-2")
				c.exec(refuseAdoption)
			}
			c.turn(context.Background(), c.root)
			c.reopen(c.state, c.work)
			c.wantNotices(parentNotice{c.primary.ID, parentThread, "[subagent-done A]", ""})
			if c.runs["question"] != 0 {
				t.Error("the question ran again")
			}
		})
	}
}

func TestSteeringSettlesBehindWaitingAndArrivingWork(t *testing.T) {
	ctx := context.Background()
	c := newSteerCase(t)
	c.wait(600, 1)
	tick := func() {
		c.wait(256, time.Now().UnixNano())
		c.must(c.e.Tasks.ReconcileSteering(ctx))
	}
	var question tasks.Admission
	c.onPrimary = func() { question = c.send(c.root, "question", "request-2") }
	c.onQuestion = func() {
		for range 4 { // passes the question while its run is still active
			tick()
		}
	}
	c.turn(ctx, c.b)
	for range 12 {
		tick()
	}
	if status := c.text(`SELECT status FROM work WHERE id=?`, question.ID); status != "completed" {
		t.Errorf("question is %s", status)
	}
}

func TestRefusedStartKeepsTheLostQuestion(t *testing.T) {
	ctx := context.Background()
	c := newSteerCase(t)
	var question tasks.Admission
	c.onPrimary = func() {
		question = c.send(c.root, "question", "request-2")
		c.exec(refuseAdoption)
	}
	c.turn(ctx, c.b)
	for range 2 {
		c.close()
		c.steerHost = openSteerHost(t, c.state, c.work, c.model)
		if err := c.e.Tasks.Start(ctx); err == nil || !strings.Contains(err.Error(), question.ID) {
			t.Fatalf("start during the refusal: %v", err)
		}
		c.stored(question)
		if open := c.text(`SELECT group_concat(status) FROM (SELECT status FROM work WHERE id IN (?,?) ORDER BY created_ns)`, c.primary.ID, question.ID); open != "running,pending" {
			t.Fatalf("a refused start left the work %s", open)
		}
		c.wantNotices()
	}
	for range 2 {
		c.reopen(c.state, c.work)
		c.wantNotices(parentNotice{c.primary.ID, parentThread, "[subagent-done A]", ""})
	}
	if c.runs["question"] != 0 {
		t.Error("the question ran again")
	}
}
