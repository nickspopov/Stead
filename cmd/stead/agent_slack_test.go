package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentSlackManifestAndTokenValidation(t *testing.T) {
	root := t.TempDir()
	for id, c := range map[string]string{"default": `{"provider":"fake"}`, "kira": `{"name":"Kira","slack":{"channelMentionOnly":true,"peerUserIds":["U2"]}}`} {
		os.MkdirAll(filepath.Join(root, "agents", id), 0700)
		os.WriteFile(filepath.Join(root, "agents", id, "config.json"), []byte(c), 0600)
	}
	for id, want := range map[string][2]string{"default": {"Stead", "/stead"}, "kira": {"Kira", "/kira"}} {
		var out bytes.Buffer
		if err := agentSlackCommand([]string{"--root", root, id, "manifest"}, nil, &out, &out); err != nil {
			t.Fatal(err)
		}
		var m struct {
			Display  struct{ Name string } `json:"display_information"`
			Features struct {
				Commands []struct{ Command string } `json:"slash_commands"`
			}
			OAuth struct {
				Scopes struct{ Bot []string }
			} `json:"oauth_config"`
			Settings struct {
				Events struct {
					Bot []string `json:"bot_events"`
				} `json:"event_subscriptions"`
				Socket bool `json:"socket_mode_enabled"`
			}
		}
		if err := json.Unmarshal(out.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		scopes, events := strings.Join(m.OAuth.Scopes.Bot, " "), strings.Join(m.Settings.Events.Bot, " ")
		if m.Display.Name != want[0] || len(m.Features.Commands) != 1 || m.Features.Commands[0].Command != want[1] || !m.Settings.Socket ||
			!strings.Contains(scopes, "chat:write") || !strings.Contains(scopes, "commands") || !strings.Contains(events, "message.im") || !strings.Contains(events, "app_mention") {
			t.Fatalf("%s manifest: %s", id, out.String())
		}
	}
	fakeKeychain(t)
	var out bytes.Buffer
	err := agentSlackCommand([]string{"kira", "set-tokens", "--root", root}, strings.NewReader("xapp-WRONG-PASTE\nxoxb-x\n"), &out, &out)
	if err == nil || strings.Contains(err.Error()+out.String(), "WRONG") {
		t.Fatalf("misplaced token accepted or echoed: %v %q", err, out.String())
	}
	if err = agentSlackCommand([]string{"kira", "set-tokens", "--root", root}, strings.NewReader("xoxb-1-a\nxapp-1-b\n"), &out, &out); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(root, "agents", "kira", "config.json"))
	var c map[string]any
	json.Unmarshal(data, &c)
	slack, _ := c["slack"].(map[string]any)
	if c["name"] != "Kira" || slack["channelMentionOnly"] != true || slack["peerUserIds"] == nil || slack["botTokenRef"] != "keychain:stead-slack-bot:kira" || strings.Contains(out.String(), "xoxb-1") {
		t.Fatalf("config after set-tokens: %s / %s", data, out.String())
	}
}
