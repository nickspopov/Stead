package store

import (
	"context"
	"path/filepath"
	"testing"
)

type seenFixture struct {
	t *testing.T
	s *Store
}

// run stores a run of conversation id that ends with status; reply is its
// answer in the local chat, "" for a final that answers nobody there.
func (f seenFixture) run(id, status, reply string) (run string, final int64) {
	f.t.Helper()
	ctx := context.Background()
	run, _, err := f.s.StartRunMessage(ctx, id, Message{Role: "user", Text: "input", Source: Source{Kind: "owner"}}, "")
	if err != nil {
		f.t.Fatal(err)
	}
	switch status {
	case "running":
	case "completed":
		final, err = f.s.CompleteRun(ctx, run, Message{Role: "assistant", Text: "final"}, reply != "", nil)
	default:
		err = f.s.FinishRun(ctx, run, status, nil)
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return run, final
}

func (f seenFixture) unseen(id string) Unseen {
	f.t.Helper()
	all, err := f.s.Unseen(context.Background(), "")
	if err != nil {
		f.t.Fatal(err)
	}
	one, err := f.s.Unseen(context.Background(), id)
	if err != nil || one[id] != all[id] {
		f.t.Fatalf("one %+v, listed %+v, %v", one[id], all[id], err)
	}
	u := all[id]
	u.ReadFrom = 0
	return u
}

func (f seenFixture) want(what, id string, want Unseen) {
	f.t.Helper()
	if got := f.unseen(id); got != want {
		f.t.Fatalf("%s: unseen %+v, want %+v", what, got, want)
	}
}

func (f seenFixture) mark(id string, seen Seen, changed bool) {
	f.t.Helper()
	if got, err := f.s.MarkSeen(context.Background(), id, seen); err != nil || got != changed {
		f.t.Fatalf("mark %+v: changed %v, %v; want %v", seen, got, err, changed)
	}
}

func openSeen(t *testing.T) seenFixture {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return seenFixture{t, s}
}

func (f seenFixture) conversation() string {
	f.t.Helper()
	id, err := f.s.CreateConversation(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func TestSeenWatermarksOnlyMoveForward(t *testing.T) {
	f := openSeen(t)
	id, other := f.conversation(), f.conversation()
	f.run(id, "completed", "")
	f.run(id, "cancelled", "")
	f.want("a silent and a cancelled run", id, Unseen{})
	_, first := f.run(id, "completed", "one")
	_, second := f.run(id, "completed", "two")
	f.want("two replies", id, Unseen{MessageID: second})
	f.mark(id, Seen{MessageID: first}, true)
	f.want("the first was seen", id, Unseen{MessageID: second})
	f.mark(id, Seen{MessageID: second}, true)
	f.want("both were seen", id, Unseen{})
	f.mark(id, Seen{MessageID: first}, false)
	f.mark(id, Seen{MessageID: second}, false)
	f.want("a late and a repeated report", id, Unseen{})
	// A position this conversation does not have yet must not hide what comes.
	f.mark(id, Seen{MessageID: second + 100, ActionSeq: 5}, false)
	_, foreign := f.run(other, "completed", "elsewhere")
	_, third := f.run(id, "completed", "three")
	f.run(other, "completed", "")
	_, silent := f.run(id, "completed", "")
	f.mark(id, Seen{MessageID: silent - 2}, false) // a row of the other conversation, above the unseen reply
	f.want("a new reply", id, Unseen{MessageID: third})
	f.want("another conversation", other, Unseen{MessageID: foreign})
}

func TestSeenRunOutcomes(t *testing.T) {
	f := openSeen(t)
	id, other := f.conversation(), f.conversation()
	_, reply := f.run(id, "completed", "answer")
	old, _ := f.run(id, "failed", "")
	f.want("a reply and a failure", id, Unseen{MessageID: reply, FailedRun: old})
	next, _ := f.run(id, "running", "")
	f.want("a newer run supersedes the failure, not the reply", id, Unseen{MessageID: reply})
	f.mark(id, Seen{RunID: next}, false) // its outcome is still to come
	if err := f.s.FinishRun(context.Background(), next, "interrupted", nil); err != nil {
		t.Fatal(err)
	}
	f.mark(id, Seen{RunID: old}, true)
	f.want("seeing run N leaves N+1", id, Unseen{MessageID: reply, FailedRun: next})
	f.mark(id, Seen{RunID: next}, true)
	f.mark(id, Seen{RunID: old}, false)
	f.want("a late report of the older run", id, Unseen{MessageID: reply})
	foreign, _ := f.run(other, "failed", "")
	f.mark(id, Seen{RunID: foreign}, false)
	f.want("a run of another conversation", other, Unseen{FailedRun: foreign})
}

func TestReadFromSkipsTheOwnersOwnMessage(t *testing.T) {
	f := openSeen(t)
	id := f.conversation()
	_, seen := f.run(id, "completed", "seen")
	f.mark(id, Seen{MessageID: seen}, true)
	_, first := f.run(id, "completed", "first")
	f.run(id, "completed", "second")
	all, err := f.s.Unseen(context.Background(), id)
	// The input of a run is the row before its final here.
	if err != nil || all[id].ReadFrom != first-1 {
		t.Fatalf("read from %d, want %d: %v", all[id].ReadFrom, first-1, err)
	}
}

func TestBackgroundIsQuietAndLeavingItClears(t *testing.T) {
	ctx := context.Background()
	f := openSeen(t)
	id := f.conversation()
	set := func(on bool) {
		t.Helper()
		if err := f.s.SetConversationBackground(ctx, id, on); err != nil {
			t.Fatal(err)
		}
	}
	f.run(id, "completed", "before")
	set(true)
	f.run(id, "completed", "during")
	f.run(id, "failed", "")
	if all, err := f.s.Unseen(ctx, ""); err != nil || len(all) != 0 {
		t.Fatalf("in Background: %+v, %v", all, err)
	}
	going, _ := f.run(id, "running", "")
	set(false)
	f.want("left Background", id, Unseen{})
	final, err := f.s.CompleteRun(ctx, going, Message{Role: "assistant", Text: "late"}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.want("a run that ended after leaving", id, Unseen{MessageID: final})
	set(false)
	f.want("a repeated command", id, Unseen{MessageID: final})
}

func TestResidentCountersAreIndependent(t *testing.T) {
	ctx := context.Background()
	f := openSeen(t)
	id, err := f.s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reply := func(key string) int64 {
		t.Helper()
		run, _, err := f.s.StartResidentRunMessage(ctx, id, Message{Role: "user", Text: "q", Source: Source{Kind: "owner"}}, key, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		// The flag of an ordinary run says nothing here: the input decides.
		final, err := f.s.CompleteRun(ctx, run, Message{Role: "assistant", Text: "a"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return final
	}
	reply("slack:C:1")
	f.want("a Slack reply", id, Unseen{})
	final := reply("local:1")
	if _, err = f.s.db.Exec(`INSERT INTO resident_actions(id,conversation_id,run_id,kind,text,target_message_id,input_key,audience,created_ns)
SELECT 'a'||n,?1,(SELECT id FROM runs LIMIT 1),'message','t',?2,'',CASE n WHEN 3 THEN 'slack' ELSE 'local' END,n FROM (SELECT 1 AS n UNION SELECT 2 UNION SELECT 3)`, id, final-1); err != nil {
		t.Fatal(err)
	}
	f.want("a final and actions", id, Unseen{MessageID: final, ActionSeq: 2})
	f.mark(id, Seen{ActionSeq: 3}, false) // a Slack action above the local ones
	f.mark(id, Seen{ActionSeq: 1}, true)
	f.mark(id, Seen{MessageID: final}, true)
	f.want("the final and one action were seen", id, Unseen{ActionSeq: 2})
	f.mark(id, Seen{ActionSeq: 2}, true)
	f.want("all seen", id, Unseen{})
	next := reply("local:2")
	slack := reply("slack:C:2")
	f.mark(id, Seen{MessageID: next - 1}, false) // the input, a raw Activity row
	f.mark(id, Seen{MessageID: slack}, false)
	f.want("raw rows and Slack finals clear nothing", id, Unseen{MessageID: next})
}

// A thing that was seen stays seen while something newer is unseen.
func TestRunSeen(t *testing.T) {
	ctx := context.Background()
	f := openSeen(t)
	id := f.conversation()
	answered, first := f.run(id, "completed", "one")
	failed, _ := f.run(id, "failed", "")
	f.mark(id, Seen{MessageID: first, RunID: failed}, true)
	again, _ := f.run(id, "failed", "")
	newer, second := f.run(id, "completed", "two")
	for _, c := range []struct {
		name string
		item Seen
		want bool
	}{
		{"seen answer", Seen{RunID: answered}, true},
		{"unseen answer", Seen{RunID: newer}, false},
		{"seen failure behind newer runs", Seen{RunID: failed}, true},
		{"unseen failure behind a newer run", Seen{RunID: again}, false},
		{"seen message", Seen{MessageID: first, RunID: answered}, true},
		{"unseen message", Seen{MessageID: second, RunID: newer}, false},
		{"unseen action", Seen{ActionSeq: 1, RunID: answered}, false},
		{"unknown run", Seen{RunID: "missing"}, false},
	} {
		if got, err := f.s.RunSeen(ctx, id, c.item); err != nil || got != c.want {
			t.Fatalf("%s: %v, %v", c.name, got, err)
		}
	}
	if err := f.s.SetConversationBackground(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.RunSeen(ctx, id, Seen{RunID: newer}); err != nil || !got {
		t.Fatalf("in Background: %v, %v", got, err)
	}
}

func TestUpgradeCountsEverythingAsSeen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f := seenFixture{t, s}
	replied, failed, running := f.conversation(), f.conversation(), f.conversation()
	f.run(replied, "completed", "old")
	f.run(failed, "failed", "")
	f.run(running, "running", "")
	for _, column := range []string{"seen_message_id", "seen_action_seq", "seen_run_id", "seen_failed_job"} {
		if _, err = s.db.Exec("ALTER TABLE conversations DROP COLUMN " + column); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // the upgrade, then an ordinary start
		s.Close()
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if _, err = s.RecoverInterrupted(ctx); err != nil {
			t.Fatal(err)
		}
		f.s = s
		for _, id := range []string{replied, failed, running} {
			f.want("after the upgrade", id, Unseen{})
		}
	}
	defer s.Close()
	_, final := f.run(replied, "completed", "new")
	f.want("a reply after the upgrade", replied, Unseen{MessageID: final})
}
