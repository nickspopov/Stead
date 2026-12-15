package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func routingEngine(t *testing.T, db *store.Store, home string, calls *int) *Engine {
	t.Helper()
	e := archiveEngine(t, db, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		*calls++
		return provider.Result{Text: "ok"}, nil
	}))
	t.Cleanup(func() { e.Close() })
	e.Config.BoardHome = home
	return e
}

func setResidentSlack(t *testing.T, db *store.Store, id string, epoch int64, slack store.ResidentSlack) {
	t.Helper()
	state, err := db.Resident(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	next := state.Settings
	next.Slack = slack
	if err = db.UpdateResidentSettings(t.Context(), id, epoch, state.Settings, next); err != nil {
		t.Fatal(err)
	}
}

func residentOffOn(t *testing.T, e *Engine, id string, epoch int64) {
	t.Helper()
	for _, step := range []func(context.Context, string, int64) error{e.BeginResidentStop, e.FinishResidentStop, e.StartResident} {
		if err := step(t.Context(), id, epoch); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResidentOffBacksUpRoutingAndRestoresOnlyOnRequest(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setResidentSlack(t, db, id, 1, store.ResidentSlack{DM: true, Mentions: true})
	calls := 0
	e := routingEngine(t, db, home, &calls)
	if err = e.BeginResidentStop(ctx, ordinary, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(home, "resident", "slack-routing-1.json")
	info, err := os.Lstat(backup)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if dir, err := os.Lstat(filepath.Dir(backup)); err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatal(dir, err)
	}
	raw, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil || len(fields) != 4 || fields["conversation"] == nil || fields["epoch"] == nil || fields["savedAt"] == nil ||
		string(fields["slack"]) == "" {
		t.Fatalf("backup fields %s: %v", raw, err)
	}
	var flags map[string]json.RawMessage
	if err = json.Unmarshal(fields["slack"], &flags); err != nil || len(flags) != 2 || string(flags["dm"]) != "true" || string(flags["mentions"]) != "true" {
		t.Fatalf("backup flags %s: %v", raw, err)
	}

	// A crash while stopping: restart finishes Off and keeps the cleared
	// routing and the backup pointer.
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = store.Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e = routingEngine(t, db, home, &calls)
	if err = e.RecoverResident(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := db.Resident(ctx, id)
	if err != nil || state.Mode != store.ResidentOff || state.Settings.Slack != (store.ResidentSlack{}) {
		t.Fatal(state, err)
	}
	if _, err = e.RestoreResidentRouting(ctx, id, 1); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if state, err = db.Resident(ctx, id); err != nil || state.Epoch != 2 || state.Settings.Slack != (store.ResidentSlack{}) || calls != 0 {
		t.Fatal("start restored or woke", state, calls, err)
	}
	if note, accept, err := e.ResidentRoutingNote(ctx, ordinary, 2); err != nil || note != "" || accept != nil {
		t.Fatal(note, err)
	}
	note, accept, err := e.ResidentRoutingNote(ctx, id, 2)
	if err != nil || !strings.Contains(note, backup) || len(accept) != 1 || string(accept[store.ResidentRoutingNotedKey]) != "1" {
		t.Fatal(note, accept, err)
	}
	if err = db.PutStates(ctx, accept); err != nil {
		t.Fatal(err)
	}
	if note, _, err = e.ResidentRoutingNote(ctx, id, 2); err != nil || note != "" {
		t.Fatal("note shown twice", note, err)
	}
	for range 2 {
		if slack, err := e.RestoreResidentRouting(ctx, id, 2); err != nil || slack != (store.ResidentSlack{DM: true, Mentions: true}) {
			t.Fatal(slack, err)
		}
	}
	if state, err = db.Resident(ctx, id); err != nil || state.Settings.Slack != (store.ResidentSlack{DM: true, Mentions: true}) || calls != 0 {
		t.Fatal(state, calls, err)
	}
}

func TestResidentRoutingBackupFailsClosed(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setResidentSlack(t, db, id, 1, store.ResidentSlack{Mentions: true})
	calls := 0
	e := routingEngine(t, db, "", &calls)
	linked, elsewhere, open, filed := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	if err = os.Symlink(elsewhere, filepath.Join(linked, "resident")); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(open, "resident"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(open, "resident"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(filed, "resident"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(elsewhere, "target"), filepath.Join(filed, "resident", "slack-routing-1.json")); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{"", "relative", linked, open, filed} {
		e.Config.BoardHome = home
		if err = e.BeginResidentStop(ctx, id, 1); err == nil || !strings.Contains(err.Error(), "stays on") {
			t.Fatalf("home %q: %v", home, err)
		}
		if state, err := db.Resident(ctx, id); err != nil || state.Mode != store.ResidentOn || state.Settings.Slack != (store.ResidentSlack{Mentions: true}) {
			t.Fatal(home, state, err)
		}
		if _, _, err = db.ResidentRoutingBackup(ctx); !errors.Is(err, store.ErrNotFound) {
			t.Fatal(home, err)
		}
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatal("wrote through a symlink", entries, err)
	}
	// With nothing routed there is nothing to back up, so Off needs no home.
	setResidentSlack(t, db, id, 1, store.ResidentSlack{})
	e.Config.BoardHome = ""
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
}

func TestResidentRepeatedOffKeepsBackupAndRestoreRefusesConflicts(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := routingEngine(t, db, home, &calls)
	setResidentSlack(t, db, id, 1, store.ResidentSlack{DM: true})
	residentOffOn(t, e, id, 1)
	first := filepath.Join(home, "resident", "slack-routing-1.json")
	saved, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	residentOffOn(t, e, id, 2)
	if raw, err := os.ReadFile(first); err != nil || string(raw) != string(saved) {
		t.Fatal("first backup replaced", err)
	}
	if _, err = os.Lstat(filepath.Join(home, "resident", "slack-routing-2.json")); !os.IsNotExist(err) {
		t.Fatal("empty Off wrote a backup", err)
	}
	note, accept, err := e.ResidentRoutingNote(ctx, id, 3)
	if err != nil || !strings.Contains(note, first) {
		t.Fatal(note, err)
	}

	setResidentSlack(t, db, id, 3, store.ResidentSlack{Mentions: true})
	if _, err = e.RestoreResidentRouting(ctx, id, 3); !errors.Is(err, store.ErrInvalidState) {
		t.Fatal("restore replaced new routing", err)
	}
	if state, err := db.Resident(ctx, id); err != nil || state.Settings.Slack != (store.ResidentSlack{Mentions: true}) {
		t.Fatal(state, err)
	}
	setResidentSlack(t, db, id, 3, store.ResidentSlack{})
	pointer, _, err := db.ResidentRoutingBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "slack-routing-1.json")
	if err = os.WriteFile(outside, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	moved := pointer
	moved.Path = outside
	raw, _ := json.Marshal(moved)
	if err = db.PutState(ctx, store.ResidentRoutingBackupKey, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RestoreResidentRouting(ctx, id, 3); err == nil {
		t.Fatal("restored from outside the agent home")
	}
	raw, _ = json.Marshal(pointer)
	if err = db.PutState(ctx, store.ResidentRoutingBackupKey, raw); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(first, first+".real"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(first+".real", first); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RestoreResidentRouting(ctx, id, 3); err == nil {
		t.Fatal("restored through a symlink")
	}
	if err = os.Rename(first+".real", first); err != nil {
		t.Fatal(err)
	}
	if state, err := db.Resident(ctx, id); err != nil || state.Settings.Slack != (store.ResidentSlack{}) {
		t.Fatal(state, err)
	}

	// A step that showed the epoch 1 note commits after a new Off recorded the
	// epoch 3 backup: the new note is still shown after the next On.
	setResidentSlack(t, db, id, 3, store.ResidentSlack{Mentions: true})
	if err = e.BeginResidentStop(ctx, id, 3); err != nil {
		t.Fatal(err)
	}
	if err = db.PutStates(ctx, accept); err != nil {
		t.Fatal(err)
	}
	if err = e.FinishResidentStop(ctx, id, 3); err != nil {
		t.Fatal(err)
	}
	if err = e.StartResident(ctx, id, 3); err != nil {
		t.Fatal(err)
	}
	third := filepath.Join(home, "resident", "slack-routing-3.json")
	if note, _, err = e.ResidentRoutingNote(ctx, id, 4); err != nil || !strings.Contains(note, third) {
		t.Fatal(note, err)
	}
	if slack, err := e.RestoreResidentRouting(ctx, id, 4); err != nil || slack != (store.ResidentSlack{Mentions: true}) || calls != 0 {
		t.Fatal(slack, calls, err)
	}
}

func TestResidentConcurrentStopKeepsTheWinningBackup(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := routingEngine(t, db, home, &calls)
	setResidentSlack(t, db, id, 1, store.ResidentSlack{DM: true})
	read, release := make(chan struct{}), make(chan struct{})
	first := true
	residentStopRead = func() {
		if first {
			first = false
			close(read)
			<-release
		}
	}
	t.Cleanup(func() { residentStopRead = func() {} })
	stale := make(chan error, 1)
	go func() { stale <- e.BeginResidentStop(ctx, id, 1) }()
	<-read
	// The first attempt read DM and waits before its backup write; routing
	// changes to mentions and a second attempt (as from the Resident's own
	// cell) stops the Resident.
	setResidentSlack(t, db, id, 1, store.ResidentSlack{Mentions: true})
	won := make(chan error, 1)
	go func() { won <- e.BeginResidentStop(ctx, id, 1) }()
	select {
	case err = <-won:
		t.Errorf("second stop attempt did not wait for the first: %v", err)
		close(release)
		<-stale
	case <-time.After(200 * time.Millisecond):
		close(release)
		if err = <-stale; !errors.Is(err, store.ErrInvalidState) {
			t.Fatal(err)
		}
		err = <-won
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if slack, err := e.RestoreResidentRouting(ctx, id, 2); err != nil || slack != (store.ResidentSlack{Mentions: true}) {
		t.Fatal("restore applied a losing attempt's backup", slack, err)
	}
}
