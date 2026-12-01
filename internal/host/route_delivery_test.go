package host_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// TestRenderedRouteMatchesDelivery runs each kind of host event through the
// real queue, engine and host delivery and checks that the reply route written
// into the model's input names where the final text actually went.
func TestRenderedRouteMatchesDelivery(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 64), answer: func(provider.Request) (provider.Result, error) { return provider.Result{Text: "FINAL"}, nil }}
	f := newFixture(t, p, "")
	slackRoot, _ := f.e.StartConversation(ctx)
	f.slackRoute(t, slackRoot)
	localRoot, _ := f.e.StartConversation(ctx)
	parent, _ := f.e.StartConversation(ctx)
	db, err := sql.Open("sqlite", filepath.Join(f.home, "tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	poll := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	workOf := func(query string, args ...any) string {
		var id string
		poll("work row", func() bool { return db.QueryRow(query, args...).Scan(&id) == nil })
		return id
	}
	admitted := func(a tasks.Admission, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	var child, sibling tasks.Agent
	cases := []struct {
		name, want string // want: the route line's prefix
		conv       func() string
		admit      func() string
	}{
		{"Slack bash-done", "reply: Slack thread - final text is not posted", func() string { return slackRoot }, func() string {
			return admitted(f.h.Tasks.Enqueue(tasks.WithRunDestination(ctx, slackRoot, slackRoot), slackRoot, "proc-1", "[bash-done]\n{}", store.Source{Kind: "host", Event: "bash-done", ID: "h1"}))
		}},
		{"session-create on a Slack root", "reply: Slack thread - this turn's final text is posted", func() string { return slackRoot }, func() string {
			return admitted(f.h.Tasks.Enqueue(ctx, slackRoot, "session-create:"+slackRoot, "[agent-message from peer:ops]\n\nhello", store.Source{Kind: "agent", ID: localRoot, Name: "ops", Relation: "peer"}))
		}},
		{"jobs.schedule destination= on a local root", "reply: local - use your final text", func() string { return localRoot }, func() string {
			job, err := f.h.Tasks.Schedule(ctx, tasks.JobSpec{Name: "nightly", Prompt: "check", ConversationID: localRoot, Destination: localRoot, Timezone: "UTC", Kind: "once", At: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			return workOf(`SELECT id FROM work WHERE job_id=?`, job.ID)
		}},
		{"session-create on a local root with a destination", "reply: local - this turn's final text answers the owner", func() string { return localRoot }, func() string {
			return admitted(f.h.Tasks.Enqueue(tasks.WithRunDestination(ctx, localRoot, localRoot), localRoot, "session-create:"+localRoot, "[agent-message from peer:ops]\n\nhello", store.Source{Kind: "agent", ID: parent, Name: "ops", Relation: "peer"}))
		}},
		{"child brief", "reply: parent - your final text is your report", func() string { return child.ID }, func() string {
			if child, err = f.h.Tasks.Spawn(ctx, parent, "worker", "[task from parent]\n\nbrief"); err != nil {
				t.Fatal(err)
			}
			return workOf(`SELECT id FROM work WHERE conversation_id=? AND sender_id=?`, child.ID, parent)
		}},
		{"child bash-done", "reply: parent - your final text reaches the parent", func() string { return child.ID }, func() string {
			return admitted(f.h.Tasks.Enqueue(ctx, child.ID, "proc-2", "[bash-done]\n{}", store.Source{Kind: "host", Event: "bash-done", ID: "h2"}))
		}},
		{"sibling message to a child", "reply: none", func() string { return child.ID }, func() string {
			if sibling, err = f.h.Tasks.Spawn(ctx, parent, "helper", "[task from parent]\n\nbrief"); err != nil {
				t.Fatal(err)
			}
			return admitted(f.h.Tasks.SendWithMode(ctx, sibling.ID, child.ID, "hi", "[agent-message from sibling:helper]\n\nhi", "follow_up"))
		}},
	}
	routeOf := func(conv, id string) string {
		t.Helper()
		rows, _, err := f.e.Store.MessagesAfter(ctx, conv, 0, 200, 4096)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			if m.Source != nil && m.Source.WorkID == id {
				_, rest, _ := strings.Cut(m.Text.Text, "\n")
				route, _, _ := strings.Cut(rest, "\n")
				return route
			}
		}
		return ""
	}
	notices := func(id string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM work WHERE dedup_key='completion:'||?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// agree checks a route line against the observed delivery of the run's final text.
	agree := func(name, want, route string, posted bool, notices int) {
		t.Helper()
		var ok bool
		switch {
		case strings.HasPrefix(route, "reply: Slack thread - this turn's final text is posted"):
			ok = posted && notices == 0
		case strings.HasPrefix(route, "reply: Slack thread - final text is not posted"), strings.HasPrefix(route, "reply: local"):
			ok = !posted && notices == 0
		case strings.HasPrefix(route, "reply: parent"):
			ok = !posted && notices == 1
		case strings.HasPrefix(route, "reply: none"):
			ok = !posted && notices == 0
		}
		if !strings.HasPrefix(route, want) || !ok {
			t.Errorf("%s: route %q (want %q); Slack posted %v, parent notices %d", name, route, want, posted, notices)
		}
	}
	settled := func(name, id string) {
		poll(name+" settled", func() bool {
			var done bool
			return db.QueryRow(`SELECT status IN ('completed','failed') AND delivery_status IN ('','delivered') AND (notify_parent=0 OR notified=1) FROM work WHERE id=?`, id).Scan(&done) == nil && done
		})
	}
	for _, c := range cases {
		before := f.slack.count()
		id := c.admit()
		settled(c.name, id)
		agree(c.name, c.want, routeOf(c.conv(), id), f.slack.count() > before, notices(id))
	}

	slackDB, err := sql.Open("sqlite", filepath.Join(f.home, "slack.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer slackDB.Close()

	// A heartbeat steered into a direct Slack turn of a desktop conversation
	// that only has a reply-only thread: it shares that turn's final, which the
	// Slack transport posts to the thread the turn came from.
	desktop := f.create(t, "create-desktop", "desktop")
	if _, err = slackDB.Exec(`INSERT INTO routes(id,conversation,channel,thread,reply_only) VALUES('r2',?,'C2','2.0',1)`, desktop); err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() {
		text, err := f.e.RespondInput(ctx, desktop, "slack:C2:2.1", "block: from Slack")
		if err != nil {
			t.Error(err)
		}
		answer <- text
	}()
	for text := range p.started {
		if text == "block: from Slack" {
			break
		}
	}
	before := f.slack.count()
	beat := admitted(f.h.Tasks.EnqueueWithMode(ctx, desktop, "beat", "[heartbeat review]\n\nstatus", "steer", store.Source{Kind: "job", ID: "j9", Name: "review"}))
	close(p.release)
	if final := <-answer; final != "FINAL" {
		t.Fatalf("direct Slack turn answered %q", final)
	}
	settled("steered heartbeat", beat)
	// The direct turn's answer goes back to the Slack transport (returned above), not through host delivery.
	if f.slack.count() != before {
		t.Error("steered heartbeat was posted on its own")
	}
	agree("heartbeat steered into a reply-only Slack turn", "reply: Slack thread - this turn's final text is posted", routeOf(desktop, beat), true, notices(beat))

	// Transport off at render time, on later: the route follows stored routing,
	// and the queued owner final reaches Slack once the transport returns.
	f.slack.off.Store(true)
	before = f.slack.count()
	queued := admitted(f.h.Tasks.Enqueue(ctx, slackRoot, "session-create:retry", "[agent-message from peer:ops]\n\nagain", store.Source{Kind: "agent", ID: localRoot, Name: "ops", Relation: "peer"}))
	poll("failed delivery attempt", func() bool {
		var failed bool
		return db.QueryRow(`SELECT status='completed' AND delivery_status='pending' AND delivery_error<>'' FROM work WHERE id=?`, queued).Scan(&failed) == nil && failed
	})
	event := admitted(f.h.Tasks.Enqueue(tasks.WithRunDestination(ctx, slackRoot, slackRoot), slackRoot, "proc-3", "[bash-done]\n{}", store.Source{Kind: "host", Event: "bash-done", ID: "h3"}))
	settled("event while the transport is off", event)
	if f.slack.count() != before {
		t.Fatal("posted while the transport was off")
	}
	f.slack.off.Store(false)
	settled("queued owner final after the transport returns", queued)
	agree("owner final queued while the transport is off", "reply: Slack thread - this turn's final text is posted", routeOf(slackRoot, queued), f.slack.count() == before+1, notices(queued))
	agree("host event while the transport is off", "reply: Slack thread - final text is not posted", routeOf(slackRoot, event), false, notices(event))

	// A conversation whose only Slack binding is a pending /new anchor: host
	// delivery targets it (the real outbox retries until the anchor binds).
	anchor, _ := f.e.StartConversation(ctx)
	if _, err = slackDB.Exec(`INSERT INTO outbox(id,channel,thread,text,new_conversation) VALUES('pending','D1','','start',?)`, anchor); err != nil {
		t.Fatal(err)
	}
	before = f.slack.count()
	first := admitted(f.h.Tasks.Enqueue(ctx, anchor, "session-create:"+anchor, "[agent-message from peer:ops]\n\nstart", store.Source{Kind: "agent", ID: localRoot, Name: "ops", Relation: "peer"}))
	settled("pending anchor", first)
	agree("first prompt on a pending /new anchor", "reply: Slack thread - this turn's final text is posted", routeOf(anchor, first), f.slack.count() == before+1, notices(first))
}
