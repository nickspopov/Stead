package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func sessionStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conversation, err := db.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return db, conversation
}

// perProcess splits the fake CLI log at each process start.
func perProcess(rows []fakeLog) [][]fakeLog {
	var out [][]fakeLog
	for _, row := range rows {
		if row.Kind == "argv" {
			out = append(out, nil)
		}
		if len(out) > 0 {
			out[len(out)-1] = append(out[len(out)-1], row)
		}
	}
	return out
}

func argvOf(rows []fakeLog) []string {
	var argv []string
	_ = json.Unmarshal(logged(rows, "argv")[0], &argv)
	return argv
}

func flag(argv []string, name string) string {
	if i := slices.Index(argv, name); i >= 0 && i+1 < len(argv) {
		return argv[i+1]
	}
	return ""
}

// userFrames returns the user frames a process got and how many of them were
// replayed without a model turn.
func userFrames(rows []fakeLog) (frames, replayed int) {
	for _, raw := range logged(rows, "frame") {
		var f struct {
			Type        string `json:"type"`
			ShouldQuery *bool  `json:"shouldQuery"`
		}
		_ = json.Unmarshal(raw, &f)
		if f.Type == "user" {
			frames++
			if f.ShouldQuery != nil {
				replayed++
			}
		}
	}
	return frames, replayed
}

func transcriptOf(t *testing.T, cli *ClaudeCLI, session string) string {
	t.Helper()
	path, err := cli.transcript(session)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeCLINativeSession(t *testing.T) {
	resumes := []string{"restart", "system change", "long home"}
	for _, name := range append(resumes, "resume failure", "divergence", "unexpected output", "output at shutdown", "crash", "copied transcript", "transcript written since") {
		t.Run(name, func(t *testing.T) {
			var env []string
			switch name {
			case "unexpected output":
				env = []string{"FAKE_CLAUDE_EXTRA=1"}
			case "output at shutdown":
				env = []string{"FAKE_CLAUDE_TERM_FLUSH=1"}
			}
			cli, logs := fakeClaudeCLI(t, "text", env...)
			db, conversation := sessionStore(t)
			cli.Home, cli.Sessions = t.TempDir(), db
			if name == "long home" {
				// The CLI shortens long project names with a hash; Stead finds sessions by id.
				cli.Home = filepath.Join(cli.Home, strings.Repeat("h", 160))
			}
			ctx := context.Background()
			req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
			req.Conversation = conversation
			first, err := cli.Complete(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			record, found, err := db.CLISession(ctx, conversation, ClaudeCLIProvider)
			argv := argvOf(logs())
			transcript := transcriptOf(t, cli, record.SessionID)
			if err != nil || !found || record.SeenCount != 2 || record.Fingerprint != "" || transcript == "" ||
				flag(argv, "--session-id") != record.SessionID || flag(argv, "--system-prompt-snapshot") != "off" || slices.Contains(argv, "--no-session-persistence") {
				t.Fatalf("record = %+v %v %v, transcript %q, argv = %q", record, found, err, transcript, argv)
			}
			req.Messages = append(recordStep(req.Messages, first, nil), Message{Role: "user", Text: "And plus one?"})
			restarted := func(env ...string) *ClaudeCLI {
				cli.Close()
				next := &ClaudeCLI{Command: cli.Command, Env: append(slices.Clone(cli.Env), env...), Home: cli.Home, Sessions: db}
				t.Cleanup(next.Close)
				return next
			}
			next := cli
			switch name {
			case "restart", "long home", "output at shutdown":
				next = restarted()
			case "system change":
				req.System += " Memory revision 2."
			case "resume failure":
				next = restarted("FAKE_CLAUDE_RESUME_FAIL=1")
			case "divergence":
				req.Messages[0].Text = "Compute 6*7, edited."
			case "unexpected output":
				// Let the reader queue the event the fake writes after its result.
				time.Sleep(300 * time.Millisecond)
			case "crash":
				// The first process is still parked: no clean end was recorded.
				next = &ClaudeCLI{Command: cli.Command, Env: cli.Env, Home: cli.Home, Sessions: db}
				t.Cleanup(next.Close)
			case "copied transcript", "transcript written since":
				next = restarted()
				data, err := os.ReadFile(transcript)
				if err == nil && name == "copied transcript" {
					err = os.Remove(transcript)
				} else if err == nil {
					data = append(data, "{}\n"...)
				}
				if err == nil {
					err = os.WriteFile(transcript, data, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err = next.Complete(ctx, req); err != nil {
				t.Fatal(err)
			}
			processes := perProcess(logs())
			last := processes[len(processes)-1]
			frames, replayed := userFrames(last)
			after, _, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider)
			if slices.Contains(resumes, name) {
				if len(processes) != 2 || flag(argvOf(last), "--resume") != record.SessionID || frames != 1 || replayed != 0 || after.SessionID != record.SessionID || after.SeenCount != 4 {
					t.Fatalf("processes = %d, argv = %q, frames = %d/%d, record = %+v", len(processes), argvOf(last), frames, replayed, after)
				}
				return
			}
			want := 2
			if name == "resume failure" {
				want = 3
				if flag(argvOf(processes[1]), "--resume") != record.SessionID {
					t.Fatalf("no resume attempt: %q", argvOf(processes[1]))
				}
			}
			if len(processes) != want || flag(argvOf(last), "--session-id") == "" || flag(argvOf(last), "--session-id") == record.SessionID ||
				frames != 2 || replayed != 1 || after.SessionID != flag(argvOf(last), "--session-id") {
				t.Fatalf("processes = %d, argv = %q, frames = %d/%d, record = %+v", len(processes), argvOf(last), frames, replayed, after)
			}
			// The new session replaced the earlier one.
			if _, err = os.Stat(transcript); !os.IsNotExist(err) {
				t.Fatalf("earlier transcript kept: %v", err)
			}
		})
	}
}

// A failed resume falls back to a new session; when that session cannot be
// recorded, its process is reaped with the error.
func TestClaudeCLIResumeFallbackOwnFailureReaps(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "text")
	path := filepath.Join(t.TempDir(), "stead.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	conversation, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cli.Home, cli.Sessions = t.TempDir(), db
	req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
	req.Conversation = conversation
	first, err := cli.Complete(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	cli.Close()
	// Recording the resumed session succeeds; recording a new one fails.
	raw, err := sql.Open("sqlite", path)
	if err == nil {
		_, err = raw.Exec(`CREATE TRIGGER new_session BEFORE INSERT ON cli_sessions WHEN NEW.session_id NOT IN (SELECT session_id FROM cli_sessions) BEGIN SELECT RAISE(ABORT, 'new session refused'); END`)
		raw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	next := &ClaudeCLI{Command: cli.Command, Env: append(slices.Clone(cli.Env), "FAKE_CLAUDE_RESUME_FAIL=1"), Home: cli.Home, Sessions: db}
	t.Cleanup(next.Close)
	req.Messages = append(recordStep(req.Messages, first, nil), Message{Role: "user", Text: "And plus one?"})
	if _, err = next.Complete(ctx, req); err == nil || !strings.Contains(err.Error(), "new session refused") {
		t.Fatalf("err = %v", err)
	}
	// A reaped process may die before it logs its pid, so the test checks its
	// own children: one still running is the leak.
	if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
		t.Fatalf("a CLI process remains: pid %d, %v", pid, err)
	}
}

// A copy of a Stead home holds the original home's records. The copy neither
// resumes nor deletes the sessions they name.
func TestClaudeCLIRecordOfAnotherHome(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "text")
	db, resumed := sessionStore(t)
	deleted, err := db.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cli.Home, cli.Sessions = t.TempDir(), db
	ctx := context.Background()
	requests := map[string]Request{}
	for _, id := range []string{resumed, deleted} {
		req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
		req.Conversation = id
		first, err := cli.Complete(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Messages = append(recordStep(req.Messages, first, nil), Message{Role: "user", Text: "And plus one?"})
		requests[id] = req
	}
	cli.Close()
	original := map[string]string{}
	for _, id := range []string{resumed, deleted} {
		record, _, _ := db.CLISession(ctx, id, ClaudeCLIProvider)
		original[id] = transcriptOf(t, cli, record.SessionID)
	}
	copied := &ClaudeCLI{Command: cli.Command, Env: cli.Env, Home: t.TempDir(), Sessions: db}
	t.Cleanup(copied.Close)
	if _, err = copied.Complete(ctx, requests[resumed]); err != nil {
		t.Fatal(err)
	}
	processes := perProcess(logs())
	last := processes[len(processes)-1]
	record, _, _ := db.CLISession(ctx, resumed, ClaudeCLIProvider)
	canonical, _ := copied.canonical(resumed)
	if frames, replayed := userFrames(last); flag(argvOf(last), "--session-id") == "" || frames != 2 || replayed != 1 || record.Dir != canonical {
		t.Fatalf("argv = %q, frames = %d/%d, record = %+v", argvOf(last), frames, replayed, record)
	}
	if err = db.PurgeConversation(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	if err = copied.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.CLISession(ctx, deleted, ClaudeCLIProvider); found {
		t.Fatal("foreign record kept")
	}
	for _, path := range original {
		if _, err = os.Stat(path); err != nil {
			t.Fatalf("original home's transcript deleted: %v", err)
		}
	}
}

// A session belongs to the config dir that made it, also when config dirs share
// their transcripts: another one neither resumes nor deletes it.
func TestClaudeCLIConfigDirOwnsItsSessions(t *testing.T) {
	servers := `{"response":{"mcpServers":[]}}`
	cli, logs := fakeClaudeCLI(t, "text", `FAKE_CLAUDE_TOOLS=["Read"]`, "FAKE_CLAUDE_SERVERS="+servers)
	db, conversation := sessionStore(t)
	cli.Home, cli.Sessions = t.TempDir(), db
	ctx := context.Background()
	base := t.TempDir()
	projects, personal, work, other := filepath.Join(base, "projects"), filepath.Join(base, "personal"), filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{projects, personal, work, other} {
		err := os.Mkdir(dir, 0o700)
		if err == nil && dir != projects {
			err = os.Symlink(projects, filepath.Join(dir, "projects"))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "process-value")
	cli.Env = append(cli.Env, "CLAUDE_CONFIG_DIR="+personal)
	before := slices.Clone(cli.Env)
	with := func(configDir string) *ClaudeCLI {
		next := &ClaudeCLI{Command: cli.Command, Env: cli.Env, ConfigDir: configDir, Home: cli.Home, Sessions: db}
		t.Cleanup(next.Close)
		return next
	}
	req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
	req.Conversation = conversation
	var record store.CLISession
	var last *ClaudeCLI
	for i, step := range []struct {
		configDir string
		resumes   bool
	}{{"", false}, {"", true}, {work, false}, {work, true}, {other, false}, {"", false}, {"", true}} {
		last = with(step.configDir)
		result, err := last.Complete(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		last.Close()
		req.Messages = append(recordStep(req.Messages, result, nil), Message{Role: "user", Text: "And plus one?"})
		processes := perProcess(logs())
		process := processes[len(processes)-1]
		previous := record
		record, _, _ = db.CLISession(ctx, conversation, ClaudeCLIProvider)
		want := step.configDir
		if want == "" {
			want = personal
		}
		if got := logged(process, "config"); len(processes) != i+1 || len(got) != 1 || string(got[0]) != strconv.Quote(want) {
			t.Fatalf("step %d: %d processes, config dir %s, want %s", i, len(processes), got, want)
		}
		if resumed := flag(argvOf(process), "--resume"); (resumed != "") != step.resumes || step.resumes && resumed != previous.SessionID {
			t.Fatalf("step %d: argv = %q, previous record %+v", i, argvOf(process), previous)
		}
		if i > 0 && transcriptOf(t, last, previous.SessionID) == "" {
			t.Fatalf("step %d deleted another config dir's transcript", i)
		}
		// Earlier releases compare Dir with the bare conversation dir.
		bare, _ := with("").canonical(conversation)
		if (record.Dir == bare) != (step.configDir == "") || strings.Contains(record.Dir, base) {
			t.Fatalf("step %d: record dir %q", i, record.Dir)
		}
	}
	if err := db.PurgeConversation(ctx, conversation); err != nil {
		t.Fatal(err)
	}
	if err := with(work).RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if transcriptOf(t, last, record.SessionID) == "" {
		t.Fatal("cleanup deleted another config dir's transcript")
	}

	own := with(work)
	second, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req = claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
	req.Conversation = second
	if _, err = own.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	own.Close()
	record, _, _ = db.CLISession(ctx, second, ClaudeCLIProvider)
	transcript := transcriptOf(t, own, record.SessionID)
	if err = db.PurgeConversation(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Dir(transcript), 0o500); err != nil {
		t.Fatal(err)
	}
	if err = own.RemoveDeleted(ctx); err == nil || strings.Contains(err.Error(), base) {
		t.Fatalf("failed cleanup: %v", err)
	}
	if err = os.Chmod(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = own.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(transcript); !os.IsNotExist(err) {
		t.Fatalf("own transcript kept: %v", err)
	}

	started := len(perProcess(logs()))
	if _, err = with(work).OfferedTools(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = with(work).OfferedConnectors(ctx); err != nil {
		t.Fatal(err)
	}
	for _, process := range perProcess(logs())[started:] {
		if got := logged(process, "config"); string(got[0]) != strconv.Quote(work) {
			t.Fatalf("discovery used config dir %s", got)
		}
	}
	if !slices.Equal(cli.Env, before) || os.Getenv("CLAUDE_CONFIG_DIR") != "process-value" {
		t.Fatal("a config dir changed the shared environment")
	}
}

// A conversation dir that became a symlink is refused before the session it
// would replace is deleted.
func TestClaudeCLIRotationRefusesLinkedConversationDir(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "text")
	db, conversation := sessionStore(t)
	cli.Home, cli.Sessions = t.TempDir(), db
	ctx := context.Background()
	req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
	req.Conversation = conversation
	first, err := cli.Complete(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	cli.Close()
	record, _, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider)
	transcript := transcriptOf(t, cli, record.SessionID)
	dir, moved := filepath.Join(cli.Home, conversation), filepath.Join(t.TempDir(), "moved")
	if err = os.Rename(dir, moved); err == nil {
		err = os.Symlink(moved, dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	// An edited first row needs a new session, which would replace the old one.
	req.Messages = append(recordStep(req.Messages, first, nil), Message{Role: "user", Text: "And plus one?"})
	req.Messages[0].Text = "Compute 6*7, edited."
	next := &ClaudeCLI{Command: cli.Command, Env: cli.Env, Home: cli.Home, Sessions: db}
	t.Cleanup(next.Close)
	if _, err = next.Complete(ctx, req); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("err = %v", err)
	}
	if _, err = os.Stat(transcript); err != nil {
		t.Fatalf("old transcript deleted before the refusal: %v", err)
	}
}

// A symlinked conversation dir is refused before anything runs in or below it.
func TestCLIProvidersRefuseLinkedConversationDir(t *testing.T) {
	db, conversation := sessionStore(t)
	cli, _ := fakeClaudeCLI(t, "text")
	agy, _ := fakeAgy(t, "pong")
	ctx := context.Background()
	for _, provider := range []string{ClaudeCLIProvider, AgyProvider} {
		home, target := t.TempDir(), t.TempDir()
		kept := filepath.Join(target, "gemini", "kept")
		if err := os.MkdirAll(kept, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(home, conversation)); err != nil {
			t.Fatal(err)
		}
		var err error
		if provider == ClaudeCLIProvider {
			cli.Home, cli.Sessions = home, db
			req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
			req.Conversation = conversation
			_, err = cli.Complete(ctx, req)
		} else {
			agy.Home, agy.Sessions = home, db
			req := agyRequest(Message{Role: "user", Text: "ping"})
			req.Conversation = conversation
			_, err = agy.Complete(ctx, req)
		}
		if err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Fatalf("%s: err = %v", provider, err)
		}
		if _, err = os.Stat(kept); err != nil {
			t.Fatalf("%s touched the link target: %v", provider, err)
		}
	}
}

// A memory write during a call changes the system prompt of the next step;
// the CLI turn keeps its process and the change applies from the next turn.
func TestClaudeCLISystemChangeDuringCallKeepsProcess(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
	first, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	req := conversationRequest(recordStep(messages, first, kernelOutput))
	req.System += " Memory revision 2."
	if _, err = cli.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	if n := len(logged(logs(), "argv")); n != 1 {
		t.Fatalf("processes = %d, want the parked one", n)
	}
}

func TestClaudeCLILearnsContextWindow(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "text")
	db, conversation := sessionStore(t)
	cli.Home, cli.Sessions = t.TempDir(), db
	req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
	req.Conversation = conversation
	if _, err := cli.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	restarted := &ClaudeCLI{Sessions: db}
	for _, models := range [][]Model{cli.Models(), restarted.Models()} {
		if i := slices.IndexFunc(models, func(m Model) bool { return m.ID == "haiku" }); models[i].ContextWindow != 1000000 || models[0].ContextWindow != 200000 {
			t.Fatalf("models = %+v", models)
		}
	}
}

func TestClaudeCLIRemovesDeletedConversations(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "text")
	db, conversation := sessionStore(t)
	kept, err := db.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cli.Home, cli.Sessions = t.TempDir(), db
	ctx := context.Background()
	for _, id := range []string{conversation, kept} {
		req := claudeRequest(Message{Role: "user", Text: "Compute 6*7."})
		req.Conversation = id
		if _, err = cli.Complete(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(cli.Home, conversation)
	record, _, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider)
	keptRecord, _, _ := db.CLISession(ctx, kept, ClaudeCLIProvider)
	transcript, keptTranscript := transcriptOf(t, cli, record.SessionID), transcriptOf(t, cli, keptRecord.SessionID)
	project := filepath.Dir(transcript)
	// Stead owns only the sessions it recorded: another session's transcript in
	// the same project dir, a symlink to another dir and a stray file stay.
	other := filepath.Join(project, "00000000-0000-4000-8000-000000000000.jsonl")
	outside := t.TempDir()
	if err = os.WriteFile(other, nil, 0o600); err == nil {
		err = os.Symlink(outside, filepath.Join(cli.Home, "0123456789abcdef0123456789abcdef"))
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(cli.Home, "stray"), nil, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = db.PurgeConversation(ctx, conversation); err != nil {
		t.Fatal(err)
	}
	// A parked process keeps its files.
	if err = cli.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(transcript); err != nil {
		t.Fatalf("removed while parked: %v", err)
	}
	cli.Close()
	// A transcript that cannot be looked up or removed is reported and keeps
	// the record and the working dir, so the next call retries.
	for _, locked := range []struct {
		dir  string
		mode os.FileMode
	}{{filepath.Dir(project), 0o000}, {project, 0o500}} {
		if err = os.Chmod(locked.dir, locked.mode); err != nil {
			t.Fatal(err)
		}
		if err = cli.RemoveDeleted(ctx); err == nil {
			t.Fatalf("cleanup reported success with %s mode %o", locked.dir, locked.mode)
		}
		if _, found, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider); !found {
			t.Fatal("record lost before its transcript")
		}
		if err = os.Chmod(locked.dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = cli.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{dir, transcript} {
		if _, err = os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived: %v", gone, err)
		}
	}
	if _, found, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider); found {
		t.Fatal("record survived its cleanup")
	}
	for _, stays := range []string{keptTranscript, other, outside, filepath.Join(cli.Home, "stray")} {
		if _, err = os.Stat(stays); err != nil {
			t.Fatalf("%s removed: %v", stays, err)
		}
	}
}

func TestCLIConversationsOneAtATime(t *testing.T) {
	var c cliConversations
	ctx := context.Background()
	unlock, err := c.lock(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.tryLock("c1"); ok {
		t.Fatal("second holder")
	}
	if other, ok := c.tryLock("c2"); !ok {
		t.Fatal("other conversation blocked")
	} else {
		other()
	}
	got := make(chan struct{})
	go func() {
		next, err := c.lock(ctx, "c1")
		if err == nil {
			next()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("lock did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-got
	// An exiting process holds the conversation until it is gone.
	done := c.evicting("c1")
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err = c.lock(short, "c1"); err == nil {
		t.Fatal("lock during eviction")
	}
	if err = c.evicted(short, "c1"); err == nil {
		t.Fatal("evicted returned before the process was gone")
	}
	done()
	if err = c.evicted(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if unlock, err = c.lock(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	unlock()
}

type agyMeta struct {
	SessionID string `json:"sessionId"`
	Meta      struct {
		Antigravity struct {
			SystemPrompt struct {
				Append string `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	} `json:"_meta"`
}

func TestAgyNativeSession(t *testing.T) {
	for _, name := range []string{"restart", "system change", "resume failure", "resume exits", "divergence"} {
		t.Run(name, func(t *testing.T) {
			agy, logs := fakeAgy(t, "pong")
			db, conversation := sessionStore(t)
			agy.Home, agy.Sessions = t.TempDir(), db
			ctx := context.Background()
			req := agyRequest(Message{Role: "user", Text: "ping"})
			req.Conversation = conversation
			first, err := agy.Complete(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			record, found, err := db.CLISession(ctx, conversation, AgyProvider)
			if err != nil || !found || record.SeenCount != 1 || !strings.HasPrefix(record.SessionID, "sess-") {
				t.Fatalf("record = %+v %v %v", record, found, err)
			}
			session := filepath.Join(agy.Home, conversation, "gemini", "sessions", record.SessionID)
			before := len(perProcess(logs()))
			req.Messages = append(req.Messages, Message{Role: "assistant", Text: first.Text}, Message{Role: "user", Text: "again"})
			next := agy
			switch name {
			case "restart", "resume failure", "resume exits":
				agy.Close()
				next = &Agy{Command: agy.Command, Env: agy.Env, MCPCommand: agy.MCPCommand, Home: agy.Home, Sessions: db}
				t.Cleanup(next.Close)
				if name == "resume failure" {
					err = os.Remove(session)
				} else if name == "resume exits" {
					err = os.WriteFile(session, []byte("exit"), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			case "system change":
				req.System = "You are Stead, revised."
			case "divergence":
				req.Messages[0].Text = "ping, edited"
			}
			if _, err = next.Complete(ctx, req); err != nil {
				t.Fatal(err)
			}
			processes := perProcess(logs())
			last := processes[len(processes)-1]
			got := prompts(t, last)
			after, _, _ := db.CLISession(ctx, conversation, AgyProvider)
			var resumed []agyMeta
			for _, process := range processes[before:] {
				for _, raw := range logged(process, "resume") {
					var m agyMeta
					_ = json.Unmarshal(raw, &m)
					resumed = append(resumed, m)
				}
			}
			switch name {
			case "restart", "system change":
				if len(resumed) != 1 || resumed[0].SessionID != record.SessionID || resumed[0].Meta.Antigravity.SystemPrompt.Append != req.System ||
					!slices.Equal(got, []string{"again"}) || len(logged(last, "config")) != 2 || after.SessionID != record.SessionID || after.SeenCount != 3 {
					t.Fatalf("resume = %+v, prompts = %q, config = %d, record = %+v", resumed, got, len(logged(last, "config")), after)
				}
			default:
				// A failed resume is retried once in a new process, which replays.
				if len(resumed) != map[string]int{"resume failure": 1, "resume exits": 1, "divergence": 0}[name] || len(got) != 1 || !strings.Contains(got[0], "[Stead transcript") ||
					after.SessionID == record.SessionID || after.SessionID == "" {
					t.Fatalf("resume = %+v, prompts = %q, record = %+v", resumed, got, after)
				}
				if _, err = os.Stat(session); !os.IsNotExist(err) {
					t.Fatalf("earlier session kept: %v", err)
				}
			}
			var env []string
			_ = json.Unmarshal(logged(last, "env")[0], &env)
			if !slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE") {
				t.Fatalf("env = %q", env)
			}
		})
	}
}

func TestAgyRequiresSystemPromptAppend(t *testing.T) {
	agy, _ := fakeAgy(t, "noappend")
	if _, err := agy.Status(context.Background()); err == nil || !strings.Contains(err.Error(), "agy_protocol") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgyRemovesDeletedConversations(t *testing.T) {
	agy, _ := fakeAgy(t, "pong")
	db, conversation := sessionStore(t)
	agy.Home, agy.Sessions = t.TempDir(), db
	ctx := context.Background()
	req := agyRequest(Message{Role: "user", Text: "ping"})
	req.Conversation = conversation
	if _, err := agy.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(agy.Home, conversation)
	if err := db.PurgeConversation(ctx, conversation); err != nil {
		t.Fatal(err)
	}
	if err := agy.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("removed while parked: %v", err)
	}
	agy.Close()
	if err := agy.RemoveDeleted(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("data dir survived: %v", err)
	}
}

// Only a finished process whose session is resumed later may exit by itself.
// One with an open call, or a step that is cancelled, is killed before it can
// ask the model again.
func TestClaudeCLIEndsWithoutAnotherRequest(t *testing.T) {
	ends := func(rows []fakeLog) []string {
		var how []string
		for _, raw := range logged(rows, "ended") {
			how = append(how, string(raw))
		}
		return how
	}
	pythonOpen := func(t *testing.T, cli *ClaudeCLI, req Request) {
		if result, err := cli.Complete(context.Background(), req); err != nil || len(result.ToolCalls) != 1 {
			t.Fatalf("result = %+v, %v", result, err)
		}
	}
	for name, end := range map[string]func(*testing.T, *ClaudeCLI, Request){
		"daemon stop": func(t *testing.T, cli *ClaudeCLI, req Request) {
			pythonOpen(t, cli, req)
			cli.Close()
		},
		"idle limit": func(t *testing.T, cli *ClaudeCLI, req Request) {
			pythonOpen(t, cli, req)
			cli.IdleTimeout = time.Nanosecond
			cli.EvictIdle()
		},
		"stop while python runs": func(t *testing.T, cli *ClaudeCLI, req Request) {
			run, stop := context.WithCancel(context.Background())
			defer stop()
			if result, err := cli.Complete(run, req); err != nil || len(result.ToolCalls) != 1 {
				t.Fatalf("result = %+v, %v", result, err)
			}
			if len(cli.Parked()) != 1 {
				t.Fatal("the process does not wait for the result")
			}
			stop()
			// Neither a later step nor Close is needed.
			for deadline := time.Now().Add(5 * time.Second); len(cli.Parked()) > 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the process outlives its run")
				}
			}
			cli.ending.Wait()
		},
		"changed history": func(t *testing.T, cli *ClaudeCLI, req Request) {
			pythonOpen(t, cli, req)
			req.Messages = []Message{{Role: "user", Text: "Something else."}}
			pythonOpen(t, cli, req)
		},
		"no conversation": func(t *testing.T, cli *ClaudeCLI, req Request) {
			req.Conversation = ""
			pythonOpen(t, cli, req)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, "parked")
			db, conversation := sessionStore(t)
			cli.Home, cli.Sessions = t.TempDir(), db
			req := conversationRequest([]Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}})
			req.Conversation = conversation
			end(t, cli, req)
			if how := ends(logs()); len(how) != 0 {
				t.Fatalf("the CLI was let go with an open call: %v", how)
			}
		})
	}
	t.Run("cancelled step", func(t *testing.T) {
		cli, logs := fakeClaudeCLI(t, "cancel")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := cli.Complete(ctx, conversationRequest(nil)); done <- err }()
		for len(logged(logs(), "frame")) < 2 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if how := ends(logs()); len(how) != 0 {
			t.Fatalf("the CLI was let go during a step: %v", how)
		}
		assertGone(t, logs())
	})
	for name, env := range map[string]string{"finished": "", "finished, slow exit": "FAKE_CLAUDE_SLOW_EXIT=1", "finished, helper left": "FAKE_CLAUDE_GRANDCHILD=1"} {
		t.Run(name, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, "text", env)
			db, conversation := sessionStore(t)
			cli.Home, cli.Sessions = t.TempDir(), db
			req := conversationRequest([]Message{{Role: "user", Text: "Compute 6*7."}})
			req.Conversation = conversation
			if _, err := cli.Complete(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			cli.Close()
			assertGone(t, logs())
			for _, raw := range logged(logs(), "grandchild") {
				// The kill is sent before Close returns; the process ends a moment later.
				pid, _ := strconv.Atoi(string(raw))
				for deadline := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("helper %d outlives Close", pid)
					}
				}
			}
			record, _, err := db.CLISession(context.Background(), conversation, ClaudeCLIProvider)
			// A killed process may leave half a transcript: it is never resumed.
			if killed := name == "finished, slow exit"; err != nil || (record.Fingerprint == "") != killed || len(ends(logs())) != 1 {
				t.Fatalf("record = %+v, %v, ended %v", record, err, ends(logs()))
			}
		})
	}
}
