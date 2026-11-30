package slack

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlashCommandNameAndChannelMentionOnly(t *testing.T) {
	s, err := New(Config{BotToken: "b", AppToken: "a", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(t.TempDir(), "slack.sqlite"), Command: "/kira", ChannelMentionOnly: true}, &testHandler{})
	profileOK(t, err)
	defer s.Close()
	command := `{"envelope_id":"E","payload":{"team_id":"TOWNER","user_id":"UOWNER","channel_id":"D1","trigger_id":"T1","command":"/kira","text":"help"}}`
	if e, err := s.normalize([]byte(command)); err != nil || e == nil || e.Kind != "command" {
		t.Fatalf("configured slash command rejected: %v %v", e, err)
	}
	if e, _ := s.normalize([]byte(strings.Replace(command, "/kira", "/stead", 1))); e != nil {
		t.Fatal("another agent's /stead command accepted")
	}
	plain := `{"envelope_id":"E","payload":{"team_id":"TOWNER","event_id":"EV","event":{"type":"message","user":"UOWNER","channel":"C1","channel_type":"channel","thread_ts":"1","ts":"2","text":"hi"}}}`
	if e, _ := s.normalize([]byte(plain)); e != nil {
		t.Fatal("plain channel message woke a mention-only agent")
	}
	if e, err := s.normalize([]byte(strings.Replace(plain, `"type":"message"`, `"type":"app_mention"`, 1))); err != nil || e == nil || e.Kind != "mention" {
		t.Fatal("channel app mention rejected")
	}
	if e, err := s.normalize([]byte(strings.NewReplacer(`"C1"`, `"D1"`, `"channel"}`, `"im"}`, `"channel_type":"channel"`, `"channel_type":"im"`).Replace(plain))); err != nil || e == nil || !e.Direct {
		t.Fatal("DM rejected by a mention-only agent")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.controls(ctx) }()
	accept(t, s, inbound{Kind: "command", EventID: "slash/T1", Workspace: "TOWNER", User: "UOWNER", Channel: "D1", Direct: true, Text: "help"})
	var reply string
	eventually(t, func() bool { return s.ledger.db.QueryRow(`SELECT text FROM outbox`).Scan(&reply) == nil })
	cancel()
	<-done
	if strings.Contains(reply, "/stead") || !strings.Contains(reply, "/kira model") {
		t.Fatalf("help reply does not name the agent's command: %s", reply)
	}

	def := newTestService(t, &testHandler{}, "http://127.0.0.1:1/")
	if e, err := def.normalize([]byte(plain)); err != nil || e == nil {
		t.Fatal("default agent ignored a plain owner channel message")
	}
	if e, err := def.normalize([]byte(strings.Replace(command, "/kira", "/stead", 1))); err != nil || e == nil {
		t.Fatal("default command /stead rejected")
	}
}
