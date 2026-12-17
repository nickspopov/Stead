package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func settingsCall(e *Engine, id string, args map[string]any) (ResidentSettingsView, error) {
	payload, _ := json.Marshal(args)
	raw, err := e.capability(context.Background(), id, "resident.settings", payload)
	var view ResidentSettingsView
	if err == nil {
		err = json.Unmarshal(raw, &view)
	}
	return view, err
}

func TestResidentSettingsCapability(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	e.Config.MemoryPrompt = "# Memory and continuity\nMemory body."
	e.Config.VoiceName = "Kestrel"
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, id, "helper", "wait")
	if err != nil {
		t.Fatal(err)
	}
	var read ResidentSettingsView
	if err = json.Unmarshal(describedCall(t, e, id, "resident.settings", map[string]any{}), &read); err != nil {
		t.Fatal(err)
	}
	describedCall(t, e, id, "resident.settings", map[string]any{"preview": true, "prompt": "p", "budgetTokens": 90000, "tailTokens": 9000, "segmentTokens": 8000, "foldTargetTokens": 1000, "mergeFanIn": 8, "instructions": map[string]bool{"recall": false}, "revision": read.Revision})
	defaults := store.DefaultResidentSettings()
	if read.Prewarm != "unsupported" || read.Mode != store.ResidentOn || read.Epoch != 1 || read.Revision == "" || read.Settings.MergeFanIn != 6 || read.Units["foldTargetTokens"] == "" ||
		read.Instructions != residentInstructions(e.Config.MemoryPrompt, defaults, false, "") || !strings.Contains(read.Applies, "next run") {
		t.Fatalf("read %+v", read)
	}
	for _, caller := range []string{other, child.ID} {
		if _, err = settingsCall(e, caller, map[string]any{}); err == nil || !strings.Contains(err.Error(), "only the Resident") {
			t.Fatalf("caller %s: %v", caller, err)
		}
	}
	for _, args := range []map[string]any{
		{"agreement": true, "revision": read.Revision},
		{"mode": "off", "revision": read.Revision},
		{"model": "x", "revision": read.Revision},
		{"conversation": other, "revision": read.Revision},
		{"instructions": map[string]bool{"weather": true}, "revision": read.Revision},
		{"tailTokens": defaults.BudgetTokens, "revision": read.Revision},
		{"mergeFanIn": 1, "revision": read.Revision},
		{"foldTokens": 1500, "foldTargetTokens": 1500, "revision": read.Revision},
		{"foldTokens": 1500, "revision": read.Revision},
		{"foldTargetTokens": defaults.SegmentTokens, "revision": read.Revision},
		{"tailTokens": 9000},
		{"revision": read.Revision},
	} {
		if _, err = settingsCall(e, id, args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	voiced, err := settingsCall(e, id, map[string]any{"preview": true, "voiceInstructions": "Call me captain."})
	if err != nil || voiced.Settings.VoiceInstructions != "Call me captain." || !strings.HasPrefix(voiced.VoiceCallInstructions, "You are the voice of Kestrel") ||
		!strings.HasSuffix(voiced.VoiceCallInstructions, "\n\nVoice instructions:\nCall me captain.") || read.VoiceCallInstructions != e.ResidentVoiceInstructions("") ||
		strings.Contains(read.VoiceCallInstructions, "Voice instructions:") || !strings.Contains(read.Units["voiceInstructions"], "8192") || !strings.Contains(read.Applies, "next voice call") {
		t.Fatalf("voice preview %v %+v", err, voiced)
	}
	if _, err = settingsCall(e, id, map[string]any{"preview": true, "voiceInstructions": strings.Repeat("x", store.MaxResidentVoiceInstructionsBytes+1)}); err == nil {
		t.Fatal("oversized voice instructions accepted")
	}
	preview, err := settingsCall(e, id, map[string]any{"preview": true, "instructions": map[string]bool{"recall": false, "folding": false}})
	if err != nil || strings.Contains(preview.Instructions, "## Recall") || strings.Contains(preview.Instructions, "## Folding") || !strings.Contains(preview.Instructions, "## Communication") {
		t.Fatalf("preview %v %q", err, preview.Instructions)
	}
	if again, _ := settingsCall(e, id, map[string]any{}); again.Revision != read.Revision || again.Settings != read.Settings {
		t.Fatal("preview wrote")
	}
	none := map[string]bool{"communication": false, "folding": false, "recall": false, "memory": false, "heartbeat": false, "selfManagement": false}
	cleared, err := settingsCall(e, id, map[string]any{"instructions": none, "tailTokens": 9000, "revision": read.Revision})
	if err != nil || cleared.Instructions != "" || cleared.Settings.TailTokens != 9000 || cleared.Revision == read.Revision || cleared.Settings.Prompt != "" {
		t.Fatalf("all notes off: %v %+v", err, cleared)
	}
	// A retry with the stale revision fails every time and changes nothing.
	for range 2 {
		if _, err = settingsCall(e, id, map[string]any{"tailTokens": 8000, "revision": read.Revision}); !errors.Is(err, ErrStaleResidentSettings) {
			t.Fatalf("stale retry: %v", err)
		}
	}
	if state, _ := e.Store.Resident(ctx, id); state.Settings.TailTokens != 9000 || state.Settings.Instructions != (store.ResidentInstructions{}) {
		t.Fatalf("stored %+v", state.Settings)
	}
	// The owner replaces all settings, agreement included, which the Resident cannot.
	full := cleared.Settings
	full.Instructions.Recall, full.Agreement = true, true
	owner, err := e.UpdateResidentSettings(ctx, cleared.Revision, full, false)
	if err != nil || !strings.Contains(owner.Instructions, "## Recall") || strings.Contains(owner.Instructions, "## Memory") || owner.Settings != full {
		t.Fatalf("owner write: %v %q", err, owner.Instructions)
	}
	if state, _ := e.Store.Resident(ctx, id); state.Settings != full {
		t.Fatalf("owner write stored %+v", state.Settings)
	}
	if messages, _ := e.Store.Messages(ctx, id); len(messages) != 0 {
		t.Fatalf("a settings change wrote history: %v", messages)
	}
	// Concurrent owner writes from one revision: exactly one lands.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next := owner.Settings
			next.FoldTargetTokens = 1000 + i
			_, err := e.UpdateResidentSettings(ctx, owner.Revision, next, false)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	landed := 0
	for err := range errs {
		if err == nil {
			landed++
		} else if !errors.Is(err, ErrStaleResidentSettings) {
			t.Fatal(err)
		}
	}
	if landed != 1 {
		t.Fatalf("%d concurrent writes landed", landed)
	}
	current, err := e.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = settingsCall(e, id, map[string]any{}); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("stopping Resident read: %v", err)
	}
	stopped, err := e.ResidentSettings(ctx)
	if err != nil || stopped.Mode != store.ResidentStopping || stopped.Revision == current.Revision {
		t.Fatalf("owner read while stopping: %v %+v", err, stopped)
	}
	next := stopped.Settings
	next.FoldTargetTokens = 1500
	if _, err = e.UpdateResidentSettings(ctx, stopped.Revision, next, false); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("owner write while stopping: %v", err)
	}
	if preview, err := e.UpdateResidentSettings(ctx, stopped.Revision, next, true); err != nil || preview.Settings.FoldTargetTokens != 1500 {
		t.Fatalf("owner preview while stopping: %v %+v", err, preview)
	}
	if after, _ := e.ResidentSettings(ctx); after.Settings != current.Settings {
		t.Fatal("settings changed while stopping")
	}
}

// A Python cell changes the settings mid-run: the run keeps its admitted
// prompt, the next run and its retry after a provider failure use the new one.
func TestResidentSettingsFromPythonApplyFromNextRun(t *testing.T) {
	ctx := context.Background()
	var requests []provider.Request
	var reply func(int) (provider.Result, error)
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		return reply(len(requests))
	})
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, p, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cell := `import json
v = stead.resident.settings()
w = stead.resident.settings(tailTokens=3001, autoReply=False, instructions={"recall": False}, revision=v["revision"])
print(json.dumps({"before": v["settings"]["tailTokens"], "after": w["settings"]["tailTokens"], "recall": "## Recall" in w["instructions"]}))`
	reply = func(n int) (provider.Result, error) {
		if n == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c1", cell)}}, nil
		}
		return provider.Result{Text: "done"}, nil
	}
	if _, err = e.Respond(ctx, id, "tune yourself"); err != nil || len(requests) != 2 {
		t.Fatalf("run: %v after %d requests", err, len(requests))
	}
	var out struct {
		Before, After int
		Recall        bool
	}
	decodeCell(t, requests[1], "c1", &out)
	if out.Before != 120000 || out.After != 3001 || out.Recall {
		t.Fatalf("cell saw %+v", out)
	}
	if run := latestResidentRun(t, e, id); run.Reply != "auto" {
		t.Fatalf("the run in progress lost its admitted autoReply: %+v", run)
	}
	if requests[1].System != requests[0].System || !strings.Contains(requests[0].System, "verbatim tail 120000 tokens") || !strings.Contains(requests[0].System, "## Recall") {
		t.Fatal("the admitted prompt changed within the run")
	}
	reply = func(n int) (provider.Result, error) {
		if n == 3 {
			return provider.Result{}, errors.New("provider unavailable")
		}
		return provider.Result{Text: "again"}, nil
	}
	if _, err = e.Respond(ctx, id, "next"); err == nil {
		t.Fatal("provider failure not reported")
	}
	if _, err = e.Respond(ctx, id, "retry"); err != nil || len(requests) != 4 {
		t.Fatalf("retry: %v after %d requests", err, len(requests))
	}
	for _, r := range requests[2:] {
		if !strings.Contains(r.System, "verbatim tail 3001 tokens") || strings.Contains(r.System, "## Recall") {
			t.Fatalf("next run prompt lacks the new settings: %.300q", r.System)
		}
	}
	if requests[3].System != requests[2].System {
		t.Fatal("retry after a provider failure changed the prompt")
	}
	if run := latestResidentRun(t, e, id); run.Reply != "manual" {
		t.Fatalf("the next run ignored autoReply false: %+v", run)
	}
}

func latestResidentRun(t *testing.T, e *Engine, id string) store.ResidentRunView {
	t.Helper()
	run, _, err := e.Store.LatestRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	view, err := e.Store.ResidentRun(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func TestResidentSettingsAutoReplyAndSlack(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	e.Config.MemoryPrompt = "# Memory and continuity\nMemory body."
	e.Config.SlackConfigured = true
	e.Config.BoardHome = t.TempDir()
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view, err := settingsCall(e, id, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		slack map[string]any
		want  store.ResidentSlack
	}{
		{map[string]any{"mentions": true}, store.ResidentSlack{Mentions: true}},
		{map[string]any{"dm": true}, store.ResidentSlack{DM: true, Mentions: true}},
		{map[string]any{"dm": false}, store.ResidentSlack{Mentions: true}},
	} {
		if view, err = settingsCall(e, id, map[string]any{"slack": step.slack, "revision": view.Revision}); err != nil || view.Settings.Slack != step.want || !view.Settings.AutoReply {
			t.Fatalf("slack %v: %v %+v", step.slack, err, view.Settings)
		}
	}
	for _, bad := range []map[string]any{{"slack": map[string]any{"channel": "C1"}}, {"slack": map[string]any{"dm": "yes"}}, {"autoReply": "no"}} {
		bad["revision"] = view.Revision
		if _, err = settingsCall(e, id, bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	blocks := map[[2]bool]string{}
	for _, communication := range []bool{true, false} {
		for _, autoReply := range []bool{true, false} {
			preview, err := settingsCall(e, id, map[string]any{"preview": true, "autoReply": autoReply, "instructions": map[string]bool{"communication": communication}})
			if err != nil {
				t.Fatal(err)
			}
			if view, err = settingsCall(e, id, map[string]any{"autoReply": autoReply, "instructions": map[string]bool{"communication": communication}, "revision": view.Revision}); err != nil {
				t.Fatal(err)
			}
			stored, err := e.Store.Resident(ctx, id)
			if err != nil || stored.Settings.AutoReply != autoReply || stored.Settings.Instructions.Communication != communication {
				t.Fatalf("stored %+v %v", stored.Settings, err)
			}
			want := residentInstructions(e.Config.MemoryPrompt, stored.Settings, true, "")
			if view.Instructions != want || preview.Instructions != want || strings.Contains(want, "## Communication") != communication {
				t.Fatalf("communication %v autoReply %v: block %q", communication, autoReply, view.Instructions)
			}
			blocks[[2]bool{communication, autoReply}] = want
		}
	}
	if !strings.Contains(blocks[[2]bool{true, true}], "Auto:") || !strings.Contains(blocks[[2]bool{true, false}], "Manual:") {
		t.Fatal("communication note does not reflect the selected delivery mode")
	}
	if blocks[[2]bool{false, true}] != blocks[[2]bool{false, false}] {
		t.Fatal("autoReply changed the block while the communication note is off")
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	stopped, err := e.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := stopped.Settings
	next.AutoReply, next.Slack.DM = true, true
	if _, err = e.UpdateResidentSettings(ctx, stopped.Revision, next, false); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("write while stopping: %v", err)
	}
	if after, _ := e.ResidentSettings(ctx); after.Settings != stopped.Settings {
		t.Fatal("settings changed while stopping")
	}
}

func TestResidentSettingsWithoutResident(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	e.Config.MemoryPrompt = "# Memory and continuity\nMemory body."
	defaults := store.DefaultResidentSettings()
	read, err := e.ResidentSettings(ctx)
	if err != nil || read.Mode != ResidentAbsent || read.Epoch != 0 || read.Revision != "" || read.Settings != defaults ||
		read.Instructions != residentInstructions(e.Config.MemoryPrompt, defaults, false, "") {
		t.Fatalf("absent read: %v %+v", err, read)
	}
	next := defaults
	next.Instructions = store.ResidentInstructions{Recall: true}
	next.Agreement, next.MergeFanIn = true, 8
	preview, err := e.UpdateResidentSettings(ctx, "", next, true)
	if err != nil || preview.Mode != ResidentAbsent || preview.Revision != "" || preview.Settings != next || !strings.Contains(preview.Instructions, "## Recall") || strings.Contains(preview.Instructions, "## Memory") {
		t.Fatalf("absent preview: %v %+v", err, preview)
	}
	if _, err = e.UpdateResidentSettings(ctx, "r", next, true); !errors.Is(err, ErrStaleResidentSettings) {
		t.Fatalf("absent preview with a revision: %v", err)
	}
	next.TailTokens = next.BudgetTokens
	if _, err = e.UpdateResidentSettings(ctx, "", next, true); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("absent preview of invalid settings: %v", err)
	}
	if _, err = e.UpdateResidentSettings(ctx, "r", defaults, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent write: %v", err)
	}
	if _, err = e.Store.ResidentID(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a settings call created a Resident: %v", err)
	}
	// A window too small for the default budget lowers it to the window less
	// the Resident prompt and the tools' room; the tail is 40% of it.
	e.Models = []provider.Model{{Provider: "default", ID: "parent", ContextWindow: 200_000}, {Provider: "small", ID: "s", ContextWindow: 36_000}, {Provider: "wide", ID: "w", ContextWindow: 1_000_000}}
	e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		for _, m := range e.Models {
			if m.Provider+"/"+m.ID == selector {
				return m.Provider, m.ID, nil
			}
		}
		return "", "", errors.New("unknown model")
	}
	e.Config.ResidentSystem = strings.Repeat("house ", 1000)
	system, err := e.residentPrompt(ctx, residentPreviewSession, e.Config, defaults)
	if err != nil {
		t.Fatal(err)
	}
	budget := 200_000 - len(system)/3 - residentToolsRoomTokens
	if fitted, err := e.ResidentDefaults(ctx, "default", "parent"); err != nil || fitted.Settings.BudgetTokens != budget || fitted.Settings.TailTokens != int(math.Round(float64(budget)*0.4)) ||
		fitted.Settings.SegmentTokens != defaults.SegmentTokens || fitted.Settings.FoldTargetTokens != defaults.FoldTargetTokens {
		t.Fatalf("fitted defaults for %d: %v %+v", budget, err, fitted.Settings)
	}
	// The model chosen for a new Resident, not the home default, sets the fit.
	if wide, err := e.ResidentDefaults(ctx, "wide", "w"); err != nil || wide.Mode != ResidentAbsent || wide.Revision != "" || wide.Settings != defaults {
		t.Fatalf("wide model defaults: %v %+v", err, wide.Settings)
	}
	if narrow, err := e.ResidentDefaults(ctx, "default", "parent"); err != nil || narrow.Settings.BudgetTokens != budget {
		t.Fatalf("chosen model defaults: %v %+v", err, narrow.Settings)
	}
	for _, pair := range [][2]string{{"small", "s"}, {"nobody", "x"}, {"", "w"}, {"wide", ""}, {"wide", "wide/w"}} {
		if view, err := e.ResidentDefaults(ctx, pair[0], pair[1]); !errors.Is(err, store.ErrInvalidState) {
			t.Fatalf("%v: %v %+v", pair, err, view.Settings)
		}
	}
	if _, err := e.ResidentDefaults(ctx, "small", "s"); err == nil || !strings.Contains(err.Error(), "window of 36000 tokens") {
		t.Fatalf("small window: %v", err)
	}
	// The absent form stays accessible even with an unsuitable default.
	e.Config.Provider, e.Config.Model = "small", "s"
	if view, err := e.ResidentSettings(ctx); err != nil || view.Settings != defaults {
		t.Fatalf("initial defaults: %+v %v", view, err)
	}
	if view, err := e.ResidentDefaults(ctx, "wide", "w"); err != nil || view.Settings != defaults {
		t.Fatalf("wide selection: %+v %v", view, err)
	}
	e.Config.Provider, e.Config.Model = "default", "parent"
	if _, err := e.Store.CreateResident(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ResidentDefaults(ctx, "wide", "w"); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("defaults with a Resident: %v", err)
	}
}

// foldTokens and foldTargetTokens change one at a time, and the byte cap only
// while no target is set; the owner's full replacement is compared with the
// stored settings, and a legacy row keeps its byte cap until changed.
func TestResidentFoldSizeEdits(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	legacy := store.DefaultResidentSettings()
	legacy.FoldTargetTokens, legacy.MergeFanIn = 0, 0
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, legacy); err != nil {
		t.Fatal(err)
	}
	read, err := e.ResidentSettings(ctx)
	if err != nil || read.Settings.FoldTargetTokens != 0 || read.Settings.FoldTokens != 2000 || !strings.Contains(read.Instructions, "at most 2000 UTF-8 bytes each") {
		t.Fatalf("legacy read: %v %+v", err, read.Settings)
	}
	encoded, err := json.Marshal(read)
	if err != nil || !strings.Contains(string(encoded), `"foldTargetTokens":0`) {
		t.Fatalf("missing zero target: %s (%v)", encoded, err)
	}
	both := read.Settings
	both.FoldTokens, both.FoldTargetTokens = 1500, 1500
	if _, err = e.UpdateResidentSettings(ctx, read.Revision, both, true); !errors.Is(err, store.ErrInvalidState) || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("both at once: %v", err)
	}
	bytes := read.Settings
	bytes.FoldTokens = 1500
	read, err = e.UpdateResidentSettings(ctx, read.Revision, bytes, false)
	if err != nil {
		t.Fatalf("byte cap without a target: %v", err)
	}
	read, err = e.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	target := read.Settings
	target.FoldTargetTokens = 2500
	if read, err = e.UpdateResidentSettings(ctx, read.Revision, target, false); err != nil || !strings.Contains(read.Instructions, "about 2500 estimated tokens each") {
		t.Fatalf("target: %v %q", err, read.Instructions)
	}
	read, err = e.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bytes = read.Settings
	bytes.FoldTokens = 1000
	if _, err = e.UpdateResidentSettings(ctx, read.Revision, bytes, true); !errors.Is(err, store.ErrInvalidState) || !strings.Contains(err.Error(), "unused") {
		t.Fatalf("byte cap under a target: %v", err)
	}
	if _, err = settingsCall(e, id, map[string]any{"foldTokens": 1000, "revision": read.Revision}); err == nil || !strings.Contains(err.Error(), "unused") {
		t.Fatalf("Resident byte cap under a target: %v", err)
	}
	if got, _ := e.Store.Resident(ctx, id); got.Settings.FoldTokens != 1500 || got.Settings.FoldTargetTokens != 2500 {
		t.Fatalf("a refused edit changed settings: %+v", got.Settings)
	}
}

// The owner grants prewarm requests; the Resident, from Python, sees the
// grant and may set or pause its minutes within it but cannot change it.
func TestResidentPrewarmGrantIsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	var requests []provider.Request
	var call, cell string
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		if len(requests)%2 == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell(call, cell)}}, nil
		}
		return provider.Result{Text: "done"}, nil
	})
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, p, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	call, cell = "c1", `import json
out = {}
v = stead.resident.settings()
out["read"] = [v["settings"]["prewarmDailyLimit"], v["settings"]["prewarmMinutes"], "prewarmDailyLimit" in v["units"]]
for name, args in [("limit", {"prewarmDailyLimit": 36}), ("ungranted", {"prewarmMinutes": 45})]:
    try:
        stead.resident.settings(revision=v["revision"], **args)
        out[name] = "accepted"
    except Exception as e:
        out[name] = str(e)
print(json.dumps(out))`
	if _, err = e.Respond(ctx, id, "check"); err != nil || len(requests) != 2 {
		t.Fatalf("run: %v after %d requests", err, len(requests))
	}
	var first struct {
		Read             []any
		Limit, Ungranted string
	}
	decodeCell(t, requests[1], "c1", &first)
	if fmt.Sprint(first.Read) != "[0 0 true]" || !strings.Contains(first.Limit, "prewarmDailyLimit") || !strings.Contains(first.Ungranted, "positive daily limit") {
		t.Fatalf("first cell %+v", first)
	}
	if state, _ := e.Store.Resident(ctx, id); state.Settings != store.DefaultResidentSettings() {
		t.Fatalf("a refused call changed settings: %+v", state.Settings)
	}

	owner, err := e.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	granted := owner.Settings
	granted.PrewarmDailyLimit = 24
	if _, err = e.UpdateResidentSettings(ctx, owner.Revision, granted, false); err != nil {
		t.Fatal(err)
	}
	call, cell = "c2", `import json
v = stead.resident.settings()
on = stead.resident.settings(prewarmMinutes=45, revision=v["revision"])
paused = stead.resident.settings(prewarmMinutes=0, revision=on["revision"])
print(json.dumps({"limit": paused["settings"]["prewarmDailyLimit"], "on": on["settings"]["prewarmMinutes"], "paused": paused["settings"]["prewarmMinutes"]}))`
	if _, err = e.Respond(ctx, id, "tune"); err != nil || len(requests) != 4 {
		t.Fatalf("run: %v after %d requests", err, len(requests))
	}
	var second struct{ Limit, On, Paused int }
	decodeCell(t, requests[3], "c2", &second)
	if second != (struct{ Limit, On, Paused int }{24, 45, 0}) {
		t.Fatalf("second cell %+v", second)
	}
	if state, _ := e.Store.Resident(ctx, id); state.Settings.PrewarmDailyLimit != 24 || state.Settings.PrewarmMinutes != 0 {
		t.Fatalf("stored %+v", state.Settings)
	}
}
