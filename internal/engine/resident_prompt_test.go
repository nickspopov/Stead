package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func noInstructions() store.ResidentSettings {
	settings := store.DefaultResidentSettings()
	settings.Instructions = store.ResidentInstructions{}
	return settings
}

func TestResidentInstructionsFollowFlags(t *testing.T) {
	const memory = "# Memory and continuity\nMemory body."
	all := store.DefaultResidentSettings()
	sections := map[string]func(*store.ResidentInstructions){
		"## Communication\n": func(i *store.ResidentInstructions) { i.Communication = true },
		"## Folding\n":       func(i *store.ResidentInstructions) { i.Folding = true },
		"## Recall\n":        func(i *store.ResidentInstructions) { i.Recall = true },
		"## Memory\n":        func(i *store.ResidentInstructions) { i.Memory = true },
		"## Heartbeat\n":     func(i *store.ResidentInstructions) { i.Heartbeat = true },
		"## Settings\n":      func(i *store.ResidentInstructions) { i.SelfManagement = true },
	}
	full := residentInstructions(memory, all, true, "")
	for heading, enable := range sections {
		if strings.Count(full, heading) != 1 {
			t.Errorf("all notes: %q appears %d times", heading, strings.Count(full, heading))
		}
		one := noInstructions()
		enable(&one.Instructions)
		got := residentInstructions(memory, one, true, "")
		for other := range sections {
			if strings.Contains(got, other) != (other == heading) {
				t.Errorf("only %q selected: %q wrongly present or missing", heading, other)
			}
		}
	}
	if got := residentInstructions(memory, noInstructions(), true, ""); got != "" {
		t.Fatalf("nothing selected and no scoped instructions: %q", got)
	}
	scoped := "Scoped operational instructions (revision r1):\nOwner note."
	if got := residentInstructions(memory, noInstructions(), true, scoped); got != "# Instructions\nNotes on how your environment works, selected in the Resident settings. A note left out is still true; leaving it out changes nothing else.\n\n"+scoped {
		t.Fatalf("scoped instructions alone: %q", got)
	}
	if !strings.HasSuffix(residentInstructions(memory, all, true, scoped), "\n\n"+scoped) || !strings.Contains(full, "\nMemory body.\n\n") || strings.Contains(full, "Memory and continuity") {
		t.Fatal("scoped instructions do not close the block or the memory section is not reused once")
	}
}

func TestResidentInstructionsTrackSettingsAndSlack(t *testing.T) {
	settings := store.DefaultResidentSettings()
	withSlack := residentInstructions("", settings, true, "")
	local := residentInstructions("", settings, false, "")
	if !strings.Contains(withSlack, "when Slack routes a message here, in Slack") || strings.Contains(withSlack, "Slack is not configured") {
		t.Fatalf("communication with Slack: %q", withSlack)
	}
	if !strings.Contains(local, "Slack is not configured in this profile") || strings.Contains(local, "Slack routes") {
		t.Fatalf("communication without Slack: %q", local)
	}
	settings.Instructions.Communication = false
	if strings.Contains(residentInstructions("", settings, true, ""), "Slack") {
		t.Fatal("a disabled communication note still speaks of Slack")
	}
	settings = store.DefaultResidentSettings()
	settings.BudgetTokens, settings.TailTokens, settings.SegmentTokens, settings.FoldTargetTokens = 91000, 17000, 13000, 1200
	got := residentInstructions("", settings, false, "")
	for _, want := range []string{"budget of 91000 tokens", "up to about 4000 tokens", "the newest 17000 estimated tokens", "at least 4 messages and about 13000 estimated tokens of text",
		"media counts toward neither the window nor a segment", "holds back the newest closed segment", "folds of closed segments, about 1200 estimated tokens each, from your system prompt, memory and earlier folds, without tools",
		"context budget 91000 tokens, verbatim tail 17000 tokens, segment 13000 tokens, fold about 1200 estimated tokens each."} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
	// A legacy row without a target keeps its byte cap.
	settings.FoldTokens, settings.FoldTargetTokens = 1500, 0
	got = residentInstructions("", settings, false, "")
	if !strings.Contains(got, "folds of closed segments, at most 1500 UTF-8 bytes each,") || !strings.Contains(got, "fold at most 1500 UTF-8 bytes each.") || strings.Contains(got, "1200") {
		t.Errorf("legacy fold size: %q", got)
	}
}

func TestResidentPromptComposition(t *testing.T) {
	e, id, other := harnessTestEngine(t, nil)
	ctx := context.Background()
	harnessCall(t, e, id, "harness.create", map[string]any{"entry": map[string]any{"id": "note", "kind": "prompt", "title": "Note", "content": "Scoped owner note"}})
	e.Config.System = "ORDINARY HOUSE"
	e.Config.ResidentSystem = "RESIDENT HOUSE"
	e.Config.MemoryPrompt = "# Memory and continuity\nMemory body."
	e.Config.WorkingDirectory = t.TempDir()
	settings := store.DefaultResidentSettings()
	settings.Prompt = "Speak plainly."
	got, err := e.residentPrompt(ctx, id, e.Config, settings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "RESIDENT HOUSE\n\n# Resident prompt\nSpeak plainly.\n\n# Current runtime facts") || strings.Contains(got, "ORDINARY HOUSE") {
		t.Fatalf("resident prompt start: %.200q", got)
	}
	if strings.Contains(got, "Local date at run start") || !strings.Contains(got, "Python executable: ") || !strings.Contains(got, "These facts override") {
		t.Fatal("runtime facts must stay whole without the clock line")
	}
	block := strings.Index(got, "\n\n# Instructions\n")
	if block < 0 || strings.Count(got, "Scoped owner note") != 1 || strings.Index(got, "Scoped owner note") < block || strings.Count(got, "Memory body.") != 1 {
		t.Fatalf("instructions block: %q", got)
	}
	// The host installs the Slack callback even in profiles without a Slack slot.
	e.Slack = func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) { return nil, nil }
	got, err = e.residentPrompt(ctx, id, e.Config, settings)
	if err != nil || !strings.Contains(got, "Slack is not configured in this profile") {
		t.Fatal("no Slack transport should say so")
	}
	e.Config.SlackConfigured = true
	if got, err = e.residentPrompt(ctx, id, e.Config, settings); err != nil || !strings.Contains(got, "when Slack routes a message here") {
		t.Fatalf("Slack transport: %v", err)
	}
	empty := noInstructions()
	if got, err = e.residentPrompt(ctx, other, e.Config, empty); err != nil || strings.Contains(got, "# Instructions") || strings.Contains(got, "# Resident prompt") || strings.Contains(got, "Memory body.") {
		t.Fatalf("no notes, no scoped entries and no Resident prompt: %v %q", err, got)
	}
	ordinary, err := e.basePrompt(ctx, id, e.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ordinary, "ORDINARY HOUSE\n\n\n\n# Current runtime facts") || !strings.Contains(ordinary, "Local date at run start") || !strings.Contains(ordinary, "\n\nScoped operational instructions (revision ") || strings.Contains(ordinary, "# Instructions") {
		t.Fatalf("ordinary prompt changed shape: %q", ordinary)
	}
}
