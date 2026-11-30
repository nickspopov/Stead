package main

import (
	"strings"
	"testing"
)

func TestSystemPromptKeyRules(t *testing.T) {
	prompt := systemPrompt("Stead", "/stead", true)
	for _, rule := range []string{
		"its final text is never posted to Slack",
		"a Slack request with stead.slack.reply(text); a local one (no [Slack: ...] header) in your final text",
		"Never keep a turn open with sleep, polling",
		"Create goals, recurring jobs and heartbeats only when the owner asks",
		"A child knows only its prompt",
		"Explicit remember requests commit this turn with stead.memory.write",
		"Revise memory in place",
		"including AGENTS.md",
		"no amend, force-push, skipped hooks or AI trailers",
		"Reply in the user's language",
	} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("system prompt lacks %q", rule)
		}
	}
	if strings.Contains(prompt, "[slack]") || strings.Contains(prompt, "[local]") || strings.Contains(prompt, "{name}") || strings.Contains(prompt, "{command}") {
		t.Fatal("template markers leaked into the prompt")
	}
}

func TestSystemPromptIdentityAndSlackText(t *testing.T) {
	got := systemPrompt("Kira", "/kira", true)
	if !strings.HasPrefix(got, "You are Kira, the owner's personal assistant running in Stead. There is one model tool") {
		t.Fatalf("kira prompt: %.200s", got)
	}
	if !strings.Contains(got, "In a Slack DM with you, /kira model provider/model") || strings.Contains(got, "/stead") {
		t.Fatal("kira prompt does not name its slash command")
	}
	local := systemPrompt("Kira", "/kira", false)
	for _, slackOnly := range []string{"Slack", "/kira", "slack."} {
		if strings.Contains(local, slackOnly) {
			t.Errorf("prompt without Slack mentions %q", slackOnly)
		}
	}
	if !strings.Contains(local, "put a result, blocker or decision the owner must see in its final text") {
		t.Fatal("prompt without Slack lacks the host-event rule")
	}
}

func TestMemoryPromptIsSeparableSection(t *testing.T) {
	for _, slack := range []bool{true, false} {
		if !strings.HasPrefix(memoryPrompt, "# Memory\n") || !strings.Contains(systemPrompt("Stead", "/stead", slack), "\n\n"+memoryPrompt+"\n\n# Python and tools\n") {
			t.Fatal("memoryPrompt is not a whole section of the system prompt")
		}
	}
}
