package main

import (
	"strings"
	"testing"
)

func TestResidentSystemPromptIsTheRootHouseWithoutSessionSections(t *testing.T) {
	for _, slack := range []bool{true, false} {
		resident, root := residentSystemPrompt("Kira", "/kira", slack), systemPrompt("Kira", "/kira", slack, false)
		if !strings.HasPrefix(resident, "You are Kira. You live in Stead") || !strings.Contains(resident, "This is your Resident conversation") {
			t.Fatalf("resident intro: %.300s", resident)
		}
		work := resident[strings.Index(resident, "\n\n# One tool, a whole machine\n"):strings.Index(resident, "\n\nYour last message")]
		if len(work) < 1000 || !strings.Contains(root, work+"\n\n# Who hears you") {
			t.Fatal("tool, time and delivery sections differ from the root prompt's")
		}
		if trust := resident[strings.Index(resident, "\n\n# Other agents\n"):]; !strings.HasSuffix(root, trust) {
			t.Fatal("agent and trust sections differ from the root prompt's")
		}
		for _, absent := range []string{"# Who hears you", "The host delivers a turn's final text", "# Memory and continuity", "# Context and compaction", "# You are a subagent", "when this conversation has it", "At 75% of the window", "[root]", "[slack]", "[local]", "[child]", "{name}", "{command}", "{namespaces}", "\n\n\n"} {
			if strings.Contains(resident, absent) {
				t.Errorf("Slack %v: resident house contains %q", slack, absent)
			}
		}
		for _, rule := range []string{"A promise needs a wake-up", "A result that says queued, accepted or admitted means only that", "needs a grant the owner actually made, within its scope", "[python-state-restored], [host context], [host memory-update].", "A child knows only its brief"} {
			if !strings.Contains(resident, rule) {
				t.Errorf("Slack %v: resident house lacks %q", slack, rule)
			}
		}
		if strings.Contains(resident, "Slack is not configured here.") == slack || strings.Contains(resident, "/kira model provider/model") != slack {
			t.Errorf("Slack %v: Slack lines not filtered", slack)
		}
	}
}
