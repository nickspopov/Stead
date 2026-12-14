package tasks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func workSource(t *testing.T, s *Service, where string, args ...any) (store.Source, string) {
	t.Helper()
	var raw, prompt string
	if err := s.db.QueryRow(`SELECT source,prompt FROM work WHERE `+where, args...).Scan(&raw, &prompt); err != nil {
		t.Fatalf("%s %v: %v", where, args, err)
	}
	source, err := decodeSource(raw)
	if err != nil {
		t.Fatal(err)
	}
	return source, prompt
}

func TestAgentAdmissionsRecordSenderSource(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	builder, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	tester, err := s.Spawn(ctx, "root", "te]ster", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := workSource(t, s, `conversation_id=? AND sender_id='root'`, builder.ID); got != (store.Source{Kind: "agent", ID: "root", Name: "root", Relation: "parent"}) {
		t.Errorf("kickoff source %+v", got)
	}
	for _, m := range []struct{ from, to, key string }{{"root", builder.ID, "down"}, {builder.ID, "root", "up"}, {tester.ID, builder.ID, "side"}} {
		if _, err = s.Send(ctx, m.from, m.to, m.key, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Broadcast(ctx, builder.ID, "all", "to family", func(Agent) string { return "to family" }); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		to, key string
		want    store.Source
	}{
		{builder.ID, "down", store.Source{Kind: "agent", ID: "root", Name: "root", Relation: "parent"}},
		{"root", "up", store.Source{Kind: "agent", ID: builder.ID, Name: "builder", Relation: "child"}},
		{builder.ID, "side", store.Source{Kind: "agent", ID: tester.ID, Name: "te ster", Relation: "sibling"}},
		{"root", "all", store.Source{Kind: "agent", ID: builder.ID, Name: "builder", Relation: "child"}},
		{tester.ID, "all", store.Source{Kind: "agent", ID: builder.ID, Name: "builder", Relation: "sibling"}},
	} {
		if got, _ := workSource(t, s, `conversation_id=? AND dedup_key=?`, c.to, c.key); got != c.want {
			t.Errorf("%s -> %s: source %+v, want %+v", c.key, c.to, got, c.want)
		}
	}
}

func TestEnqueueSourceReachesInputSource(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	want := store.Source{Kind: "host", Event: "bash-done"}
	a, err := s.Enqueue(ctx, "root", "proc-1", "[bash-done]\n{}", want)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.InputSource(ctx, "task:"+a.ID); err != nil || got != (store.Source{Kind: "host", Event: "bash-done", WorkID: a.ID}) {
		t.Fatalf("input source %+v %v", got, err)
	}
	if got, err := s.InputSource(ctx, "task:unknown"); err != nil || got != (store.Source{}) {
		t.Fatalf("unknown work source %+v %v", got, err)
	}
}

func TestSteeringPassesAdmittedSource(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	a, err := s.EnqueueWithMode(ctx, "root", "local:1", "steer me", "steer", store.Source{Kind: "owner", Via: "local", RequestID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	want := store.Source{Kind: "owner", Via: "local", RequestID: "1", WorkID: a.ID}
	var got store.Source
	if _, err := s.Steer(WithRunDestination(ctx, "root", ""), "root", func(_, _ string, source store.Source) error { got = source; return nil }); err != nil || got != want {
		t.Fatalf("steered source %+v %v", got, err)
	}
}

func TestChildNoticesAreLabelledWithSubagentSource(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "build:er", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "resumed", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT id FROM work WHERE conversation_id='root' AND delivery_mode='steer' AND dedup_key LIKE 'completion:%' ORDER BY created_ns`)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 {
		t.Fatalf("notices %v", ids)
	}
	for i, want := range []struct {
		label  string
		source store.Source
	}{
		{"[subagent-done build er]\n\n", store.Source{Kind: "subagent", ID: child.ID, Name: "build:er", Status: "completed"}},
		{"[subagent-update build er]\n\n", store.Source{Kind: "subagent", ID: child.ID, Name: "build:er", Status: "completed", Update: true}},
	} {
		got, prompt := workSource(t, s, `id=?`, ids[i])
		if got != want.source || !strings.HasPrefix(prompt, want.label) {
			t.Errorf("notice %d: source %+v prompt %q", i, got, prompt)
		}
	}
}

func TestJobOccurrencesAreLabelledWithJobSource(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	past := time.Now().Add(-time.Second)
	job, err := s.Schedule(ctx, JobSpec{Name: "nightly report", Prompt: "summarize", ConversationID: "root", Timezone: "UTC", At: past})
	if err != nil {
		t.Fatal(err)
	}
	beat, err := s.Schedule(ctx, JobSpec{Name: "pulse", Prompt: "check in", Kind: "heartbeat", ConversationID: "root", Timezone: "UTC", At: past, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		job    Job
		prompt string
	}{{job, "[job nightly report]\n\nsummarize"}, {beat, "[heartbeat pulse]\n\ncheck in"}} {
		got, prompt := workSource(t, s, `job_id=?`, c.job.ID)
		if want := (store.Source{Kind: "job", ID: c.job.ID, Name: c.job.Name, JobKind: c.job.Kind}); got != want || prompt != c.prompt {
			t.Errorf("%s: source %+v prompt %q", c.job.Name, got, prompt)
		}
	}
	// The stored spec stays unlabelled, so an update cannot label twice.
	var stored string
	if err = s.db.QueryRow(`SELECT prompt FROM jobs WHERE id=?`, job.ID).Scan(&stored); err != nil || stored != "summarize" {
		t.Fatalf("stored job prompt %q %v", stored, err)
	}
}
