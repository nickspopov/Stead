package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/store"
	_ "modernc.org/sqlite"
)

var _ Store = (*store.Store)(nil)

// This adapter tests the package's atomic-store contract against real SQLite.
// The production store adapter is root-owned and needs its own schema tests.
type testStore struct {
	db                               *sql.DB
	failCreate, failPurge, failWrite bool
}

func newTestStore(t *testing.T) *testStore {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA foreign_keys=ON;
      CREATE TABLE state (key TEXT PRIMARY KEY,value TEXT NOT NULL);
      CREATE TABLE conversations(id TEXT PRIMARY KEY, background_since INTEGER);
      CREATE TABLE messages(id INTEGER PRIMARY KEY,conversation_id TEXT REFERENCES conversations(id),text TEXT);
      CREATE TABLE runs(id TEXT PRIMARY KEY,conversation_id TEXT REFERENCES conversations(id));
      CREATE TABLE run_inputs(key TEXT PRIMARY KEY,run_id TEXT REFERENCES runs(id));`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &testStore{db: db}
}
func (s *testStore) GetState(ctx context.Context, key string) (json.RawMessage, error) {
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM state WHERE key=?", key).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(text), err
}
func (s *testStore) PutState(ctx context.Context, key string, raw json.RawMessage) error {
	if s.failWrite {
		return errors.New("injected write failure")
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw))
	return err
}
func (s *testStore) CreateConversationWithState(ctx context.Context, id, key string, raw json.RawMessage, background bool, _ map[string]json.RawMessage) error {
	var bgSince any
	if background {
		bgSince = int64(1)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id, background_since) VALUES(?, ?)", id, bgSince); err != nil {
		return err
	}
	if s.failCreate {
		return errors.New("injected create failure after conversation insert")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw)); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *testStore) ConversationBackground(ctx context.Context, id string) (bool, error) {
	var bg int
	err := s.db.QueryRowContext(ctx, "SELECT background_since IS NOT NULL FROM conversations WHERE id=?", id).Scan(&bg)
	if errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrNotFound
	}
	return bg != 0, err
}
func (s *testStore) BackgroundConversations(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM conversations WHERE background_since IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
func (s *testStore) DeleteConversationWithState(ctx context.Context, id, key string, raw json.RawMessage) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{
		"DELETE FROM run_inputs WHERE run_id IN (SELECT id FROM runs WHERE conversation_id=?)",
		"DELETE FROM runs WHERE conversation_id=?",
		"DELETE FROM messages WHERE conversation_id=?",
		"DELETE FROM conversations WHERE id=?",
	} {
		if _, err = tx.ExecContext(ctx, query, id); err != nil {
			return err
		}
	}
	if s.failPurge {
		return errors.New("injected purge failure after history deletion")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw)); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *testStore) CreateResidentWithState(context.Context, string, string, json.RawMessage, store.ResidentSettings) error {
	return errors.New("test store has no resident")
}
func (s *testStore) PutSessionState(ctx context.Context, _ string, key string, raw json.RawMessage) error {
	return s.PutState(ctx, key, raw)
}
func (s *testStore) Resident(context.Context, string) (store.ResidentState, error) {
	return store.ResidentState{}, store.ErrNotFound
}
func resolver(_ context.Context, selection Selection) (Selection, error) {
	if selection.Model == "bad" {
		return Selection{}, errors.New("unsupported model")
	}
	if selection.Provider == "" {
		selection.Provider = "fixture"
	}
	if selection.Model == "" {
		selection.Model = "model-a"
	}
	return selection, nil
}
func service(t *testing.T, store *testStore, cleanup func(context.Context, string) error) *Service {
	t.Helper()
	if cleanup == nil {
		cleanup = func(context.Context, string) error { return nil }
	}
	s, err := New(Config{Store: store, Resolve: resolver, Cleanup: cleanup})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func create(t *testing.T, s *Service, name string) Session {
	t.Helper()
	item, err := s.Create(context.Background(), CreateOptions{Name: name, CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return item
}
func count(t *testing.T, store *testStore, table string) int {
	t.Helper()
	var n int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateSelectionRenameAndReload(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	s := service(t, store, nil)
	dir := t.TempDir()
	item, err := s.Create(ctx, CreateOptions{Name: "Research", Provider: "fixture", Model: "model-b", Thinking: "high", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if item.Provider != "fixture" || item.Model != "model-b" || item.Thinking != "high" || item.CWD != resolvedDir || item.Status != "active" {
		t.Fatalf("wrong metadata: %+v", item)
	}
	if count(t, store, "conversations") != 1 {
		t.Fatal("conversation not created")
	}
	before := item
	item, err = s.Rename(ctx, item.ID, "Review")
	if err != nil || item.ID != before.ID || item.Name != "Review" || item.CreatedAt != before.CreatedAt {
		t.Fatalf("rename: %+v %v", item, err)
	}
	reloaded := service(t, store, nil)
	saved, err := reloaded.RequireActive(ctx, item.ID)
	if err != nil || saved != item {
		t.Fatalf("reload: %+v %v", saved, err)
	}
	list, err := reloaded.List(ctx, false)
	if err != nil || len(list) != 1 || list[0] != item {
		t.Fatalf("list: %+v %v", list, err)
	}
	if count(t, store, "messages") != 0 {
		t.Fatal("metadata operation created history")
	}
}

func TestValidationAndAtomicCreateFailure(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	s := service(t, store, nil)
	for _, options := range []CreateOptions{
		{Name: "", CWD: t.TempDir()}, {Name: " padded", CWD: t.TempDir()},
		{Name: "new\nline", CWD: t.TempDir()}, {Name: "one", Model: "bad", CWD: t.TempDir()},
		{Name: "one", CWD: "relative"}, {Name: "one", CWD: filepath.Join(t.TempDir(), "missing")},
	} {
		if _, err := s.Create(ctx, options); err == nil {
			t.Fatalf("accepted invalid options %+v", options)
		}
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, CreateOptions{Name: "file", CWD: file}); err == nil {
		t.Fatal("accepted file cwd")
	}
	store.failCreate = true
	if _, err := s.Create(ctx, CreateOptions{Name: "one", CWD: t.TempDir()}); err == nil {
		t.Fatal("missing injected failure")
	}
	if count(t, store, "conversations") != 0 {
		t.Fatal("failed create leaked conversation")
	}
	list, err := s.List(ctx, true)
	if err != nil || len(list) != 0 {
		t.Fatalf("failed create published catalog: %+v %v", list, err)
	}
	store.failCreate = false
	create(t, s, "one")
	if _, err := s.Create(ctx, CreateOptions{Name: "one", CWD: t.TempDir()}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	if count(t, store, "conversations") != 1 {
		t.Fatal("duplicate create leaked conversation")
	}
}

func TestDeletePurgesHistoryAndKeepsOnlyTombstone(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	var s *Service
	calls := 0
	s = service(t, store, func(ctx context.Context, id string) error {
		calls++
		if _, err := s.RequireActive(ctx, id); !errors.Is(err, ErrDeleting) {
			t.Fatalf("cleanup did not observe deleting: %v", err)
		}
		// The callback may inspect service metadata: no catalog mutex held.
		if _, err := s.List(ctx, true); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	item := create(t, s, "private-name")
	for _, query := range []string{
		"INSERT INTO messages(conversation_id,text) VALUES(?, 'private history')",
		"INSERT INTO runs(id,conversation_id) VALUES('run',?)",
	} {
		if _, err := store.db.Exec(query, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec("INSERT INTO run_inputs(key,run_id) VALUES('receipt','run')"); err != nil {
		t.Fatal(err)
	}
	result, err := s.Delete(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "deleted" || result.Name != "" || result.Model != "" || result.CWD != "" {
		t.Fatalf("not minimal tombstone: %+v", result)
	}
	for _, table := range []string{"conversations", "messages", "runs", "run_inputs"} {
		if count(t, store, table) != 0 {
			t.Fatalf("retained %s", table)
		}
	}
	if _, err = s.RequireActive(ctx, item.ID); !errors.Is(err, ErrDeleted) {
		t.Fatalf("deleted still active: %v", err)
	}
	if _, err = s.Rename(ctx, item.ID, "resurrect"); !errors.Is(err, ErrDeleted) {
		t.Fatalf("deleted rename: %v", err)
	}
	if _, err = s.Delete(ctx, item.ID); err != nil || calls != 1 {
		t.Fatalf("idempotent delete: %v %d", err, calls)
	}
	visible, err := s.List(ctx, false)
	if err != nil || len(visible) != 0 {
		t.Fatalf("deleted visible: %+v %v", visible, err)
	}
	all, err := s.List(ctx, true)
	if err != nil || len(all) != 1 {
		t.Fatalf("tombstone missing: %+v %v", all, err)
	}
	replacement := create(t, s, "private-name")
	if replacement.ID == item.ID {
		t.Fatal("reused deleted identity")
	}
}

func TestDeleteFailureIsDurableAndExplicitlyRetryable(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	failCleanup := true
	calls := 0
	s := service(t, store, func(context.Context, string) error {
		calls++
		if failCleanup {
			return errors.New("cleanup interrupted")
		}
		return nil
	})
	item := create(t, s, "retry")
	if _, err := s.Delete(ctx, item.ID); err == nil {
		t.Fatal("cleanup failure missing")
	}
	if count(t, store, "conversations") != 1 {
		t.Fatal("history purged before cleanup")
	}
	reloaded := service(t, store, s.config.Cleanup)
	if _, err := reloaded.RequireActive(ctx, item.ID); !errors.Is(err, ErrDeleting) {
		t.Fatalf("deleting not durable: %v", err)
	}
	if calls != 1 {
		t.Fatal("reload automatically retried cleanup")
	}
	failCleanup = false
	store.failPurge = true
	if _, err := reloaded.Delete(ctx, item.ID); err == nil {
		t.Fatal("purge failure missing")
	}
	if count(t, store, "conversations") != 1 {
		t.Fatal("failed purge did not rollback")
	}
	if _, err := reloaded.RequireActive(ctx, item.ID); !errors.Is(err, ErrDeleting) {
		t.Fatalf("failed purge lost deleting: %v", err)
	}
	store.failPurge = false
	if _, err := reloaded.Delete(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("cleanup retry count %d", calls)
	}
}

func TestFailedRenameAndDeleteMarkLeavePreviousState(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	cleanups := 0
	s := service(t, store, func(context.Context, string) error { cleanups++; return nil })
	item := create(t, s, "original")
	store.failWrite = true
	if _, err := s.Rename(ctx, item.ID, "new"); err == nil {
		t.Fatal("rename failure missing")
	}
	if _, err := s.Delete(ctx, item.ID); err == nil {
		t.Fatal("deletion mark failure missing")
	}
	saved, err := s.RequireActive(ctx, item.ID)
	if err != nil || saved.Name != "original" || cleanups != 0 {
		t.Fatalf("failed writes changed state: %+v %v %d", saved, err, cleanups)
	}
}

func TestConcurrentCreateNameUniqueness(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	s := service(t, store, nil)
	dir := t.TempDir()
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Create(ctx, CreateOptions{Name: "same", CWD: dir})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrNameTaken) {
			t.Fatal(err)
		}
	}
	if wins != 1 || count(t, store, "conversations") != 1 {
		t.Fatalf("wins=%d", wins)
	}
}

func TestMalformedStateAndCancellationFailClosed(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	s := service(t, store, nil)
	for _, raw := range []string{`{"schema":2,"sessions":[]}`, `{"schema":1,"sessions":[],"secret":"bad"}`, `{"schema":1,"sessions":[]} {}`, `null`} {
		if err := store.PutState(ctx, CatalogKey, json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.List(ctx, false); err == nil {
			t.Fatalf("accepted malformed state %s", raw)
		}
	}
	if err := store.PutState(ctx, CatalogKey, json.RawMessage(`{"schema":1,"sessions":[]}`)); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Create(cancelled, CreateOptions{Name: "cancelled", CWD: t.TempDir()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled create: %v", err)
	}
	if count(t, store, "conversations") != 0 {
		t.Fatal("cancelled create admitted work")
	}
}

func TestCreatorMetadataPersistsWithoutClaimingLegacyOwnership(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	s := service(t, store, nil)
	creator := "11111111111111111111111111111111"
	item, err := s.Create(ctx, CreateOptions{CreatorID: creator, Name: "owned", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := service(t, store, nil).Get(ctx, item.ID)
	if err != nil || saved.CreatorID != creator {
		t.Fatalf("owner lost %+v %v", saved, err)
	}
	deleted, err := s.Delete(ctx, item.ID)
	if err != nil || deleted.CreatorID != creator || deleted.Name != "" {
		t.Fatalf("tombstone ownership fence %+v %v", deleted, err)
	}
	legacy := create(t, s, "operator")
	if legacy.CreatorID != "" {
		t.Fatal("invented legacy creator")
	}
	if _, err := s.Create(ctx, CreateOptions{CreatorID: "not-an-id", Name: "bad", CWD: t.TempDir()}); err == nil {
		t.Fatal("invalid creator accepted")
	}
}

func residentService(t *testing.T) (*Service, *store.Store, *int) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "history.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cleanups := 0
	s, err := New(Config{Store: db, Resolve: resolver, Cleanup: func(context.Context, string) error { cleanups++; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return s, db, &cleanups
}

func TestCreateResidentIsSingletonOnAtEpochOne(t *testing.T) {
	ctx := context.Background()
	s, db, _ := residentService(t)
	settings := store.DefaultResidentSettings()
	settings.Prompt = "Speak plainly."
	dir := t.TempDir()
	var wg sync.WaitGroup
	created := make(chan Session, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			item, err := s.CreateResident(ctx, CreateOptions{Name: fmt.Sprintf("resident-%d", i), Provider: "anthropic", Model: "model-r", CWD: dir}, settings)
			if err == nil {
				created <- item
			} else if !errors.Is(err, store.ErrInvalidState) {
				t.Errorf("create: %v", err)
			}
		}()
	}
	wg.Wait()
	close(created)
	if len(created) != 1 {
		t.Fatalf("%d residents created", len(created))
	}
	item := <-created
	if item.Provider != "anthropic" || item.Model != "model-r" || item.Status != "active" {
		t.Fatalf("catalog entry %+v", item)
	}
	state, err := db.Resident(ctx, item.ID)
	if err != nil || state != (store.ResidentState{Mode: store.ResidentOn, Epoch: 1, Settings: settings}) {
		t.Fatalf("resident %+v %v", state, err)
	}
	list, err := s.List(ctx, true)
	if err != nil || len(list) != 1 || list[0] != item {
		t.Fatalf("catalog %+v %v", list, err)
	}
	if ids, err := db.ListConversations(ctx); err != nil || len(ids) != 1 {
		t.Fatalf("conversations %v %v", ids, err)
	}
	ordinary, err := s.Create(ctx, CreateOptions{Name: "ordinary", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Resident(ctx, ordinary.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ordinary root became resident: %v", err)
	}
}

func TestCreateResidentRefusesProviderAndSettingsAtomically(t *testing.T) {
	ctx := context.Background()
	s, db, _ := residentService(t)
	invalid := store.DefaultResidentSettings()
	invalid.TailTokens = 0
	for _, c := range []struct {
		options  CreateOptions
		settings store.ResidentSettings
		want     error
	}{
		{CreateOptions{Name: "fixture", Model: "model-a", CWD: t.TempDir()}, store.DefaultResidentSettings(), ErrResident},
		{CreateOptions{Name: "invalid", Provider: "openai-codex", Model: "model-a", CWD: t.TempDir()}, invalid, store.ErrInvalidState},
	} {
		if _, err := s.CreateResident(ctx, c.options, c.settings); !errors.Is(err, c.want) {
			t.Fatalf("%+v: %v", c.options, err)
		}
	}
	if list, err := s.List(ctx, true); err != nil || len(list) != 0 {
		t.Fatalf("refused create published %+v %v", list, err)
	}
	if ids, _ := db.ListConversations(ctx); len(ids) != 0 {
		t.Fatalf("refused create left %v", ids)
	}
	if _, err := db.ResidentID(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused create left identity: %v", err)
	}
}

func TestResidentRefusesDeletionAndForeignProviders(t *testing.T) {
	ctx := context.Background()
	s, _, cleanups := residentService(t)
	item, err := s.CreateResident(ctx, CreateOptions{Name: "resident", Provider: "anthropic", Model: "model-r", CWD: t.TempDir()}, store.DefaultResidentSettings())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Delete(ctx, item.ID); !errors.Is(err, ErrResident) {
		t.Fatalf("delete: %v", err)
	}
	if saved, err := s.RequireActive(ctx, item.ID); err != nil || saved != item || *cleanups != 0 {
		t.Fatalf("refused delete changed %+v %v cleanups=%d", saved, err, *cleanups)
	}
	if _, err = s.SetSelection(ctx, item.ID, Selection{Provider: "fixture", Model: "model-a"}); !errors.Is(err, ErrResident) {
		t.Fatalf("foreign provider: %v", err)
	}
	if saved, _ := s.Get(ctx, item.ID); saved.Provider != "anthropic" || saved.Model != "model-r" {
		t.Fatalf("refused selection changed %+v", saved)
	}
	switched, err := s.SetSelection(ctx, item.ID, Selection{Provider: "openai-codex", Model: "model-c", Thinking: "high"})
	if err != nil || switched.Provider != "openai-codex" || switched.Model != "model-c" {
		t.Fatalf("allowed provider %+v %v", switched, err)
	}
	ordinary, err := s.Create(ctx, CreateOptions{Name: "ordinary", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetSelection(ctx, ordinary.ID, Selection{Provider: "fixture", Model: "model-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Delete(ctx, ordinary.ID); err != nil || *cleanups != 1 {
		t.Fatalf("ordinary delete %v cleanups=%d", err, *cleanups)
	}
}

func TestResidentCatalogChangesOnlyWhileOn(t *testing.T) {
	ctx := context.Background()
	s, db, _ := residentService(t)
	item, err := s.CreateResident(ctx, CreateOptions{Name: "resident", Provider: "anthropic", Model: "model-r", CWD: t.TempDir()}, store.DefaultResidentSettings())
	if err != nil {
		t.Fatal(err)
	}
	if item, err = s.Rename(ctx, item.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ from, to string }{{store.ResidentOn, store.ResidentStopping}, {store.ResidentStopping, store.ResidentOff}} {
		if err = db.TransitionResident(ctx, item.ID, 1, step.from, step.to); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Rename(ctx, item.ID, "while-"+step.to); !errors.Is(err, store.ErrResidentNotOn) {
			t.Fatalf("rename while %s: %v", step.to, err)
		}
		if _, err = s.SetSelection(ctx, item.ID, Selection{Provider: "openai-codex", Model: "model-c"}); !errors.Is(err, store.ErrResidentNotOn) {
			t.Fatalf("selection while %s: %v", step.to, err)
		}
		if saved, err := s.Get(ctx, item.ID); err != nil || saved != item {
			t.Fatalf("refused change while %s: %+v %v", step.to, saved, err)
		}
	}
	if err = db.TransitionResident(ctx, item.ID, 1, store.ResidentOff, store.ResidentOn); err != nil {
		t.Fatal(err)
	}
	if switched, err := s.SetSelection(ctx, item.ID, Selection{Provider: "openai-codex", Model: "model-c"}); err != nil || switched.Provider != "openai-codex" {
		t.Fatalf("selection after re-enable %+v %v", switched, err)
	}
	if renamed, err := s.Rename(ctx, item.ID, "back"); err != nil || renamed.Name != "back" {
		t.Fatalf("rename after re-enable %+v %v", renamed, err)
	}
}
