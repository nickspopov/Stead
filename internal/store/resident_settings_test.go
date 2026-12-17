package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestUpdateResidentSettingsComparesAndSwaps(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateResidentSettings(ctx, conversation(t, s), 1, DefaultResidentSettings(), DefaultResidentSettings()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary conversation: %v", err)
	}
	// A row written before mergeFanIn and selfManagement existed decodes with
	// them zero and still matches.
	legacy := `{"prompt":"old","agreement":false,"budgetTokens":120000,"tailTokens":24000,"segmentTokens":16000,"foldTokens":2000,"instructions":{"communication":true,"folding":true,"recall":true,"memory":true,"heartbeat":true}}`
	if _, err = s.db.Exec("UPDATE resident SET settings=?", legacy); err != nil {
		t.Fatal(err)
	}
	state, err := s.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	next := state.Settings
	next.TailTokens = 9000
	for name, attempt := range map[string]struct {
		epoch    int64
		expected ResidentSettings
		next     ResidentSettings
	}{
		"stale epoch":    {2, state.Settings, next},
		"stale settings": {1, next, next},
		"invalid":        {1, state.Settings, func() ResidentSettings { bad := next; bad.TailTokens = bad.BudgetTokens; return bad }()},
	} {
		if err = s.UpdateResidentSettings(ctx, id, attempt.epoch, attempt.expected, attempt.next); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _ := s.Resident(ctx, id); got.Settings != state.Settings {
			t.Fatalf("%s changed settings: %+v", name, got.Settings)
		}
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		handle := s
		if i%2 == 1 {
			handle = other
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mine := next
			mine.SegmentTokens = 10000 + i
			results <- handle.UpdateResidentSettings(ctx, id, 1, state.Settings, mine)
		}(i)
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrInvalidState) {
			t.Fatal(err)
		}
	}
	got, err := s.Resident(ctx, id)
	if err != nil || won != 1 || got.Settings.TailTokens != 9000 || got.Settings.SegmentTokens < 10000 {
		t.Fatalf("concurrent writers: %d won, %+v %v", won, got.Settings, err)
	}
	if err = s.TransitionResident(ctx, id, 1, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateResidentSettings(ctx, id, 1, got.Settings, next); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("stopping: %v", err)
	}
}

func TestResidentPrewarmSettings(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A row written before the prewarm fields existed grants nothing.
	legacy := `{"slack":{"dm":false,"mentions":false},"autoReply":true,"prompt":"","agreement":false,"budgetTokens":120000,"tailTokens":24000,"segmentTokens":16000,"foldTokens":2000,"instructions":{"communication":true,"folding":true,"recall":true,"memory":true,"heartbeat":true,"selfManagement":true}}`
	if _, err = s.db.Exec("UPDATE resident SET settings=?,fold_target_tokens=0", legacy); err != nil {
		t.Fatal(err)
	}
	want := DefaultResidentSettings()
	want.BudgetTokens, want.TailTokens, want.SegmentTokens, want.FoldTargetTokens, want.MergeFanIn = 120000, 24000, 16000, 0, 0
	state, err := s.Resident(ctx, id)
	if err != nil || state.Settings != want || state.Settings.PrewarmDailyLimit != 0 || state.Settings.PrewarmMinutes != 0 || state.Settings.VoiceInstructions != "" {
		t.Fatalf("legacy row: %v %+v", err, state.Settings)
	}
	for name, prewarm := range map[string][2]int{
		"negative limit":        {-1, 0},
		"limit over 36":         {37, 0},
		"minutes under 40":      {36, 39},
		"minutes over 50":       {36, 51},
		"negative minutes":      {36, -1},
		"minutes without limit": {0, 45},
	} {
		next := state.Settings
		next.PrewarmDailyLimit, next.PrewarmMinutes = prewarm[0], prewarm[1]
		if err = s.UpdateResidentSettings(ctx, id, 1, state.Settings, next); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	for _, prewarm := range [][2]int{{0, 0}, {1, 40}, {36, 50}, {36, 0}} {
		next := DefaultResidentSettings()
		next.PrewarmDailyLimit, next.PrewarmMinutes = prewarm[0], prewarm[1]
		if err = next.Validate(); err != nil {
			t.Fatalf("%v refused: %v", prewarm, err)
		}
	}
	next := state.Settings
	next.PrewarmDailyLimit, next.PrewarmMinutes = 24, 45
	if err = s.UpdateResidentSettings(ctx, id, 1, state.Settings, next); err != nil {
		t.Fatal(err)
	}
	// The legacy expectation no longer matches the stored grant.
	if err = s.UpdateResidentSettings(ctx, id, 1, state.Settings, state.Settings); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("stale write over the grant: %v", err)
	}
	if got, err := s.Resident(ctx, id); err != nil || got.Settings != next {
		t.Fatalf("stored %v %+v", err, got.Settings)
	}
}

func TestResidentVoiceInstructionsSetting(t *testing.T) {
	for name, text := range map[string]string{"over 8192 bytes": strings.Repeat("x", MaxResidentVoiceInstructionsBytes+1), "invalid UTF-8": "\xff"} {
		next := DefaultResidentSettings()
		next.VoiceInstructions = text
		if err := next.Validate(); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	next := DefaultResidentSettings()
	next.VoiceInstructions = strings.Repeat("\u20ac", MaxResidentVoiceInstructionsBytes/3)
	if err := next.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestResidentFoldTargetTokens(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored := func(handle *Store) (string, int) {
		t.Helper()
		var raw string
		var target int
		if err := handle.db.QueryRow("SELECT settings,fold_target_tokens FROM resident").Scan(&raw, &target); err != nil {
			t.Fatal(err)
		}
		// Decoders that predate the target reject unknown fields.
		if strings.Contains(raw, "foldTargetTokens") {
			t.Fatalf("target in settings JSON: %s", raw)
		}
		return raw, target
	}
	defaults := DefaultResidentSettings()
	if state, err := s.Resident(ctx, id); err != nil || state.Settings != defaults || defaults.FoldTargetTokens != 2000 {
		t.Fatalf("created %+v %v", state.Settings, err)
	}
	if _, target := stored(s); target != 2000 {
		t.Fatalf("column %d", target)
	}

	for name, sizes := range map[string][2]int{"negative": {20000, -1}, "at segment": {3000, 3000}, "over 16000": {20000, MaxFoldTargetTokens + 1}} {
		next := defaults
		next.SegmentTokens, next.FoldTargetTokens = sizes[0], sizes[1]
		if err = s.UpdateResidentSettings(ctx, id, 1, defaults, next); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	for _, target := range []int{0, 1, MaxFoldTargetTokens} {
		next := defaults
		next.SegmentTokens, next.FoldTargetTokens = MaxFoldTargetTokens+1, target
		if err = next.Validate(); err != nil {
			t.Fatalf("%d refused: %v", target, err)
		}
	}

	refused := func(name string, expected, next ResidentSettings) {
		t.Helper()
		if err := s.UpdateResidentSettings(ctx, id, 1, expected, next); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	update := func(expected, next ResidentSettings) ResidentSettings {
		t.Helper()
		if err := s.UpdateResidentSettings(ctx, id, 1, expected, next); err != nil {
			t.Fatal(err)
		}
		if state, err := s.Resident(ctx, id); err != nil || state.Settings != next {
			t.Fatalf("stored %+v %v", state.Settings, err)
		}
		return next
	}
	capEdit := defaults
	capEdit.FoldTokens = 1500
	refused("byte cap while target enabled", defaults, capEdit)
	both := capEdit
	both.FoldTargetTokens = 0
	refused("byte cap with disabling target", defaults, both)
	stale := defaults
	stale.FoldTargetTokens = 1000
	refused("stale target", stale, defaults)
	current := update(defaults, func() ResidentSettings { r := defaults; r.FoldTargetTokens = 0; return r }())
	current = update(current, func() ResidentSettings { r := current; r.FoldTokens = 1500; return r }())
	enableWithCap := current
	enableWithCap.FoldTokens, enableWithCap.FoldTargetTokens = 1000, 2500
	refused("byte cap with enabling target", current, enableWithCap)
	current = update(current, func() ResidentSettings { r := current; r.FoldTargetTokens = 2500; return r }())

	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		handle := s
		if i%2 == 1 {
			handle = other
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mine := current
			mine.FoldTargetTokens = 100 + i
			results <- handle.UpdateResidentSettings(ctx, id, 1, current, mine)
		}(i)
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrInvalidState) {
			t.Fatal(err)
		}
	}
	got, err := other.Resident(ctx, id)
	if _, target := stored(other); err != nil || won != 1 || got.Settings.FoldTargetTokens != target || target < 100 || target >= 108 {
		t.Fatalf("concurrent writers: %d won, %+v %v", won, got.Settings, err)
	}

	routed := got.Settings
	routed.Slack = ResidentSlack{DM: true}
	update(got.Settings, routed)
	if err = s.BeginResidentStop(ctx, id, 1, routed.Slack, nil); err != nil {
		t.Fatal(err)
	}
	want := routed
	want.Slack = ResidentSlack{}
	if state, err := s.Resident(ctx, id); err != nil || state.Mode != ResidentStopping || state.Settings != want {
		t.Fatalf("stopped %+v %v", state, err)
	}
	if _, target := stored(s); target != want.FoldTargetTokens {
		t.Fatalf("stop changed column to %d", target)
	}
}

func TestResidentFoldTargetColumnUpgradeKeepsByteCap(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	legacy := `{"slack":{"dm":false,"mentions":false},"autoReply":true,"prompt":"","agreement":false,"budgetTokens":120000,"tailTokens":24000,"segmentTokens":16000,"foldTokens":3000,"instructions":{}}`
	execTestSQL(t, s, "ALTER TABLE resident DROP COLUMN fold_target_tokens")
	if _, err = s.db.Exec("UPDATE resident SET settings=?", legacy); err != nil {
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
	state, err := reopened.Resident(ctx, id)
	if err != nil || state.Settings.FoldTargetTokens != 0 || state.Settings.FoldTokens != 3000 || state.Settings.FanIn() != 4 {
		t.Fatalf("upgraded %+v %v", state.Settings, err)
	}
}
