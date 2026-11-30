package main

import (
	"strings"
	"testing"
)

func TestSystemPromptKeyRules(t *testing.T) {
	for _, rule := range []string{
		"Its final text is never posted to Slack; in a Slack-bound root conversation it reaches the owner only through stead.slack.reply(text)",
		"Never keep a turn open with sleep, polling",
		"Create goals, recurring jobs and heartbeats only when the owner asks",
		"A child knows only its prompt",
		"Explicit remember requests commit this turn with memory.write",
		"Revise memory in place",
		"including AGENTS.md",
		"no amend, force-push, skipped hooks or AI trailers",
		"Reply in the user's language",
	} {
		if !strings.Contains(systemPrompt, rule) {
			t.Errorf("system prompt lacks %q", rule)
		}
	}
}

func TestMemoryPromptIsSeparableSection(t *testing.T) {
	if !strings.HasPrefix(memoryPrompt, "# Memory\n") || !strings.Contains(systemPrompt, "\n\n"+memoryPrompt+"\n\n# Python and tools\n") {
		t.Fatal("memoryPrompt is not a whole section of systemPrompt")
	}
}
