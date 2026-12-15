package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestResidentIsCreatedOnceAndSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	ordinary := conversation(t, s)
	if _, err := s.ResidentID(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent resident: %v", err)
	}
	id, err := s.CreateResident(ctx)
	if err != nil || IsArchive(id) {
		t.Fatalf("create %q %v", id, err)
	}
	if _, err = s.CreateResident(ctx); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second create: %v", err)
	}
	if ids, _ := s.ListConversations(ctx); len(ids) != 2 {
		t.Fatalf("refused create left a conversation: %v", ids)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.ResidentID(ctx); err != nil || got != id {
		t.Fatalf("reopened resident %q %v", got, err)
	}
	for conversation, want := range map[string]bool{id: true, ordinary: false, "missing": false} {
		if got, err := reopened.IsResident(ctx, conversation); err != nil || got != want {
			t.Fatalf("IsResident(%s)=%v %v", conversation, got, err)
		}
	}
}

func TestResidentConcurrentCreatesAcrossHandlesLeaveOne(t *testing.T) {
	ctx := context.Background()
	first, path := openTestStore(t)
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var wg sync.WaitGroup
	created := make(chan string, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := first
			if i%2 == 1 {
				s = second
			}
			id, err := s.CreateResident(ctx)
			if err == nil {
				created <- id
			} else if !errors.Is(err, ErrInvalidState) {
				t.Errorf("create: %v", err)
			}
		}()
	}
	wg.Wait()
	close(created)
	var ids []string
	for id := range created {
		ids = append(ids, id)
	}
	conversations, err := first.ListConversations(ctx)
	if err != nil || len(ids) != 1 || len(conversations) != 1 || conversations[0] != ids[0] {
		t.Fatalf("created %v conversations %v %v", ids, conversations, err)
	}
}

func TestResidentConversationCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, id, Message{Role: "user", Text: "keep me"}); err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeConversation(ctx, id); err == nil {
		t.Fatal("purge deleted the resident")
	}
	if err = s.DeleteConversationWithState(ctx, id, catalogKey, json.RawMessage(`"deleted"`)); err == nil {
		t.Fatal("delete removed the resident")
	}
	if raw, err := s.GetState(ctx, catalogKey); raw != nil || err != nil {
		t.Fatalf("refused delete published a tombstone: %s %v", raw, err)
	}
	messages, err := s.Messages(ctx, id)
	if err != nil || len(messages) != 1 {
		t.Fatalf("resident history %v %v", messages, err)
	}
	if got, err := s.ResidentID(ctx); err != nil || got != id {
		t.Fatalf("resident %q %v", got, err)
	}
	if err = s.ImportArchive(ctx, archiveFixture()); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("archive import into a store with a resident: %v", err)
	}
}

func TestResidentCreateWithStateStartsOnAtEpochOne(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	ordinary := conversation(t, s)
	settings := DefaultResidentSettings()
	settings.Prompt, settings.Agreement, settings.Instructions.Heartbeat = "Be brief.", true, false
	if err := s.CreateResidentWithState(ctx, "resident-id", catalogKey, json.RawMessage(`{"catalog":1}`), settings); err != nil {
		t.Fatal(err)
	}
	state, err := s.Resident(ctx, "resident-id")
	if err != nil || state != (ResidentState{Mode: ResidentOn, Epoch: 1, Settings: settings}) {
		t.Fatalf("resident %+v %v", state, err)
	}
	if raw, err := s.GetState(ctx, catalogKey); err != nil || string(raw) != `{"catalog":1}` {
		t.Fatalf("catalog %s %v", raw, err)
	}
	if _, err = s.Resident(ctx, ordinary); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	if err = s.CreateResidentWithState(ctx, "second-id", catalogKey, json.RawMessage(`{"catalog":2}`), settings); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second resident: %v", err)
	}
	invalid := settings
	invalid.FoldTokens = invalid.SegmentTokens
	if err = s.CreateResidentWithState(ctx, "third-id", catalogKey, json.RawMessage(`{"catalog":3}`), invalid); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("invalid settings: %v", err)
	}
	if raw, _ := s.GetState(ctx, catalogKey); string(raw) != `{"catalog":1}` {
		t.Fatalf("refused create changed catalog: %s", raw)
	}
	if ids, _ := s.ListConversations(ctx); len(ids) != 2 {
		t.Fatalf("refused create left a conversation: %v", ids)
	}
}

func TestResidentSettingsValidation(t *testing.T) {
	if err := DefaultResidentSettings().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ResidentSettings){
		"zero budget":       func(r *ResidentSettings) { r.BudgetTokens = 0 },
		"negative fold":     func(r *ResidentSettings) { r.FoldTokens = -1 },
		"tail over budget":  func(r *ResidentSettings) { r.TailTokens = r.BudgetTokens },
		"segment at budget": func(r *ResidentSettings) { r.SegmentTokens = r.BudgetTokens },
		"fold at segment":   func(r *ResidentSettings) { r.FoldTokens = r.SegmentTokens },
		"invalid prompt":    func(r *ResidentSettings) { r.Prompt = "\xff" },
		"long prompt":       func(r *ResidentSettings) { r.Prompt = string(make([]byte, maxResidentPromptBytes+1)) },
	} {
		settings := DefaultResidentSettings()
		change(&settings)
		if err := settings.Validate(); !errors.Is(err, ErrInvalidState) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func TestResidentTransitionsCompareModeAndEpoch(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	ordinary := conversation(t, s)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refused := []struct {
		epoch    int64
		from, to string
	}{
		{1, ResidentOn, ResidentOff}, {1, ResidentOff, ResidentStopping}, {1, ResidentStopping, ResidentOn},
		{1, ResidentOn, "paused"}, {1, ResidentOff, ResidentOn}, {2, ResidentOn, ResidentStopping},
	}
	for _, c := range refused {
		if err = s.TransitionResident(ctx, id, c.epoch, c.from, c.to); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%+v: %v", c, err)
		}
	}
	if err = s.TransitionResident(ctx, ordinary, 1, ResidentOn, ResidentStopping); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	if state, _ := s.Resident(ctx, id); state.Mode != ResidentOn || state.Epoch != 1 || state.OnSinceNS != 0 {
		t.Fatalf("refused transitions changed %+v", state)
	}
	var wg sync.WaitGroup
	wins := make(chan struct{}, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); err == nil {
				wins <- struct{}{}
			} else if !errors.Is(err, ErrInvalidState) {
				t.Errorf("transition: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatalf("%d concurrent transitions won", len(wins))
	}
	if err = s.TransitionResident(ctx, id, 1, ResidentStopping, ResidentOff); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if state, err := reopened.Resident(ctx, id); err != nil || state.Mode != ResidentOff || state.Epoch != 1 || state.OnSinceNS != 0 {
		t.Fatalf("reopened %+v %v", state, err)
	}
	before := time.Now().UnixNano()
	if err = reopened.TransitionResident(ctx, id, 1, ResidentOff, ResidentOn); err != nil {
		t.Fatal(err)
	}
	if err = reopened.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("old epoch accepted after re-enable: %v", err)
	}
	if state, err := reopened.Resident(ctx, id); err != nil || state.Mode != ResidentOn || state.Epoch != 2 || state.OnSinceNS < before || state.OnSinceNS > time.Now().UnixNano() {
		t.Fatalf("re-enabled %+v %v", state, err)
	}
}

func TestResidentIdentityOnlyTableIsUpgradedOff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := conversation(t, s)
	execTestSQL(t, s, "DROP TABLE resident")
	execTestSQL(t, s, `CREATE TABLE resident (
    singleton INTEGER PRIMARY KEY NOT NULL CHECK(singleton=1),
    conversation_id TEXT NOT NULL UNIQUE REFERENCES conversations(id)
)`)
	execTestSQL(t, s, "INSERT INTO resident(singleton,conversation_id) VALUES (1,'"+id+"')")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		reopened, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		state, err := reopened.Resident(ctx, id)
		if err != nil || state != (ResidentState{Mode: ResidentOff, Epoch: 1, Settings: DefaultResidentSettings()}) {
			t.Fatalf("upgraded %+v %v", state, err)
		}
		if err = reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPutSessionStateRefusesResidentUnlessOn(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	ordinary := conversation(t, s)
	if err := s.CreateResidentWithState(ctx, "resident-id", catalogKey, json.RawMessage(`"created"`), DefaultResidentSettings()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ordinary, "resident-id"} {
		if err := s.PutSessionState(ctx, id, catalogKey, json.RawMessage(`"`+id+`"`)); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	for _, step := range []struct{ from, to string }{{ResidentOn, ResidentStopping}, {ResidentStopping, ResidentOff}} {
		if err := s.TransitionResident(ctx, "resident-id", 1, step.from, step.to); err != nil {
			t.Fatal(err)
		}
		if err := s.PutSessionState(ctx, "resident-id", catalogKey, json.RawMessage(`"refused"`)); !errors.Is(err, ErrResidentNotOn) {
			t.Fatalf("%s: %v", step.to, err)
		}
		if raw, _ := s.GetState(ctx, catalogKey); string(raw) != `"resident-id"` {
			t.Fatalf("refused write changed catalog: %s", raw)
		}
		if err := s.PutSessionState(ctx, ordinary, "other", json.RawMessage(`"ordinary"`)); err != nil {
			t.Fatalf("ordinary root while resident %s: %v", step.to, err)
		}
	}
}

func TestResidentMergeFanInDefaultsWhenOmitted(t *testing.T) {
	ctx := context.Background()
	if got := (ResidentSettings{}).FanIn(); got != 4 {
		t.Fatalf("zero settings fan-in %d", got)
	}
	defaults := DefaultResidentSettings()
	if data, _ := json.Marshal(defaults); bytes.Contains(data, []byte("mergeFanIn")) || defaults.FanIn() != 4 {
		t.Fatalf("defaults %s", data)
	}
	for fanIn, valid := range map[int]bool{-1: false, 1: false, 2: true, 16: true, 17: false} {
		settings := DefaultResidentSettings()
		settings.MergeFanIn = fanIn
		if err := settings.Validate(); (err == nil) != valid || (valid && settings.FanIn() != fanIn) {
			t.Errorf("fan-in %d: %v", fanIn, err)
		}
	}
	s, path := openTestStore(t)
	settings := DefaultResidentSettings()
	settings.MergeFanIn = 8
	if err := s.CreateResidentWithState(ctx, "fan-in", "catalog", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if state, err := reopened.Resident(ctx, "fan-in"); err != nil || state.Settings.FanIn() != 8 {
		t.Fatalf("reopened %+v %v", state, err)
	}
	if _, err = reopened.db.Exec(`UPDATE resident SET settings='{"prompt":"","agreement":false,"budgetTokens":9000,"tailTokens":1000,"segmentTokens":2000,"foldTokens":500,"instructions":{}}'`); err != nil {
		t.Fatal(err)
	}
	if state, err := reopened.Resident(ctx, "fan-in"); err != nil || state.Settings.MergeFanIn != 0 || state.Settings.FanIn() != 4 {
		t.Fatalf("stored settings without fan-in %+v %v", state, err)
	}
}
