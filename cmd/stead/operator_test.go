package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func operatorHome(t *testing.T) (string, config) {
	t.Helper()
	home := t.TempDir()
	repo := t.TempDir()
	// A missing claudeCommand keeps auth status off the owner's real claude CLI and ~/.claude.json.
	c := config{Node: "node", Python: "python3", Repository: repo, Provider: "kimi-coding", ClaudeCommand: filepath.Join(repo, "no-claude")}
	operatorWriteConfig(t, home, c)
	return home, c
}
func operatorWriteConfig(t *testing.T, home string, c config) {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
func operatorCall(args ...string) (bool, error, string, string) {
	var out, diagnostic bytes.Buffer
	handled, err := operatorCommandIO(args, strings.NewReader(""), &out, &diagnostic)
	return handled, err, out.String(), diagnostic.String()
}

func TestOperatorDispatchAndHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"chat"}, {"status"}} {
		handled, err, _, _ := operatorCall(args...)
		if handled || err != nil {
			t.Fatalf("non-operator consumed: %v %v", handled, err)
		}
	}
	for _, args := range [][]string{{"auth", "--help"}, {"auth", "login", "--help"}, {"auth", "status", "-h"}} {
		handled, err, _, help := operatorCall(args...)
		if !handled || err != nil || !strings.Contains(help, "stead auth login [--provider codex|anthropic] [--home PATH]") {
			t.Fatalf("help failed: %v %v %s", handled, err, help)
		}
	}
	for _, args := range [][]string{{"auth"}, {"auth", "other"}, {"auth", "login", "--bad"}, {"auth", "status", "extra"}, {"auth", "status", "--provider", "anthropic"}, {"auth", "login", "--provider", "kimi"}} {
		handled, err, _, _ := operatorCall(args...)
		if !handled || err == nil {
			t.Fatalf("invalid command accepted %v", args)
		}
	}
}
func TestOperatorAuthStatusDoesNotReadCredential(t *testing.T) {
	home, _ := operatorHome(t)
	handled, err, out, _ := operatorCall("auth", "status", "--home", home)
	if !handled || err != nil || !strings.Contains(out, "not logged in") || !strings.Contains(out, "Claude CLI: unavailable") {
		t.Fatalf("%v %v %s", handled, err, out)
	}
	auth := filepath.Join(home, "auth")
	if err = os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	// Status reports which providers are stored, never credential values or account access.
	token := "synthetic-private-do-not-echo"
	path := filepath.Join(auth, "providers.json")
	for _, tc := range []struct{ data, codex, anthropic string }{
		{`{"version":1,"codex":{"access":"` + token + `"}}`, "Codex: stored login present", "Anthropic: not logged in"},
		{`{"version":1,"anthropic":{"access":"` + token + `"}}`, "Codex: not logged in", "Anthropic: stored login present"},
		{`{"version":1,"codex":{"access":"` + token + `"},"anthropic":{"access":"` + token + `"}}`, "Codex: stored login present", "Anthropic: stored login present"},
	} {
		if err = os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err, out, diagnostic := operatorCall("auth", "status", "--home", home)
		if err != nil || !strings.Contains(out, tc.codex) || !strings.Contains(out, tc.anthropic) || !strings.Contains(out, "not verified") || strings.Contains(out+diagnostic, token) {
			t.Fatalf("unsafe status: %v %s %s", err, out, diagnostic)
		}
		var stored map[string]bool
		_, err, out, _ = operatorCall("auth", "status", "--home", home, "--json")
		if err != nil || json.Unmarshal([]byte(out), &stored) != nil || stored["codex"] != strings.Contains(tc.codex, "present") || stored["anthropic"] != strings.Contains(tc.anthropic, "present") {
			t.Fatalf("JSON status: %v %s", err, out)
		}
	}
	if err = os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	_, err, out, diagnostic := operatorCall("auth", "status", "--home", home)
	if err == nil || strings.Contains(err.Error()+out+diagnostic, token) {
		t.Fatalf("malformed auth file accepted or echoed: %v %s %s", err, out, diagnostic)
	}
}
func TestOperatorLoginUsesExactHomeAndMinimalEnvironment(t *testing.T) {
	home, c := operatorHome(t)
	fake := filepath.Join(t.TempDir(), "fake-node")
	script := `#!/bin/sh
if [ -n "$KIMI_API_KEY$SLACK_BOT_TOKEN$SLACK_APP_TOKEN$STEAD_AUTH_FILE$UNRELATED_PRIVATE" ]; then exit 45; fi
if [ "$STEAD_AUTH_LOCK_PYTHON" != "explicit-python" ]; then exit 46; fi
printf 'arg:%s\n' "$@"
`
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c.Node = fake
	c.Python = "explicit-python"
	operatorWriteConfig(t, home, c)
	for _, key := range []string{"KIMI_API_KEY", "SLACK_BOT_TOKEN", "SLACK_APP_TOKEN", "UNRELATED_PRIVATE"} {
		t.Setenv(key, "synthetic-secret")
	}
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	// STEAD_AUTH_FILE selects the file, passed as --auth-file; the variable itself is not forwarded.
	t.Setenv("STEAD_AUTH_FILE", filepath.Join(canonical, "auth", "providers.json"))
	for _, tc := range []struct {
		args     []string
		provider string
	}{{nil, "codex"}, {[]string{"--provider", "codex"}, "codex"}, {[]string{"--provider", "anthropic"}, "anthropic"}} {
		handled, err, out, diagnostic := operatorCall(append([]string{"auth", "login", "--home", home}, tc.args...)...)
		if !handled || err != nil {
			t.Fatalf("login: %v %v %s", handled, err, diagnostic)
		}
		want := "arg:" + filepath.Join(c.Repository, "provider", "login.mjs") + "\narg:--provider\narg:" + tc.provider + "\narg:--auth-file\narg:" + filepath.Join(canonical, "auth", "providers.json") + "\n"
		if out != want {
			t.Fatalf("wrong bridge invocation: %q want %q", out, want)
		}
	}
	info, err := os.Stat(filepath.Join(home, "auth"))
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("private auth directory: %v %v", info, err)
	}
}
func TestOperatorLoginUnderHostRootUsesRootAuth(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "agents", "default")
	if err = os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	// A hosted profile's config.json has no executables; stead host takes them from host.json.
	operatorWriteConfig(t, home, config{Provider: "kimi-coding"})
	fake := filepath.Join(t.TempDir(), "fake-node")
	if err = os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'arg:%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	data, err := json.Marshal(hostConfig{Python: "python3", Node: fake, Repository: repo, ClaudeCommand: filepath.Join(repo, "no-claude")})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "host.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	authFile := filepath.Join(root, "auth", "providers.json")
	_, err, out, diagnostic := operatorCall("auth", "login", "--home", home)
	if err != nil || !strings.Contains(out, "arg:--auth-file\narg:"+authFile+"\n") {
		t.Fatalf("hosted login: %v %q %s", err, out, diagnostic)
	}
	if _, err = os.Stat(filepath.Join(home, "auth")); !os.IsNotExist(err) {
		t.Fatalf("hosted login created a profile auth directory: %v", err)
	}
	_, err, out, _ = operatorCall("auth", "status", "--home", home)
	if err != nil || !strings.Contains(out, "Auth file: "+authFile+"\n") {
		t.Fatalf("hosted status: %v %s", err, out)
	}

	// $STEAD_AUTH_FILE names a file shared with other roots, for login and status alike.
	shared := filepath.Join(t.TempDir(), "shared", "providers.json")
	t.Setenv("STEAD_AUTH_FILE", shared)
	_, err, out, diagnostic = operatorCall("auth", "login", "--home", home)
	if err != nil || !strings.Contains(out, "arg:--auth-file\narg:"+shared+"\n") {
		t.Fatalf("shared login: %v %q %s", err, out, diagnostic)
	}
	if err = os.WriteFile(shared, []byte(`{"version":1,"anthropic":{"access":"synthetic"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err, out, _ = operatorCall("auth", "status", "--home", home)
	if err != nil || !strings.Contains(out, "Auth file: "+shared+"\n") || !strings.Contains(out, "Anthropic: stored login present") {
		t.Fatalf("shared status: %v %s", err, out)
	}
	t.Setenv("STEAD_AUTH_FILE", "shared/providers.json")
	if _, err, _, _ = operatorCall("auth", "status", "--home", home); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative STEAD_AUTH_FILE accepted: %v", err)
	}
}

func TestOperatorAuthRefusesUnsafePaths(t *testing.T) {
	for _, kind := range []string{"public-directory", "symlink-directory", "public-file", "symlink-file"} {
		t.Run(kind, func(t *testing.T) {
			home, _ := operatorHome(t)
			auth := filepath.Join(home, "auth")
			outside := t.TempDir()
			if kind == "symlink-directory" {
				if err := os.Symlink(outside, auth); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(auth, 0700); err != nil {
					t.Fatal(err)
				}
				if kind == "public-directory" {
					if err := os.Chmod(auth, 0755); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "public-file" {
					path := filepath.Join(auth, "providers.json")
					if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "symlink-file" {
					if err := os.Symlink(filepath.Join(outside, "token"), filepath.Join(auth, "providers.json")); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, action := range []string{"status", "login"} {
				_, err, _, _ := operatorCall("auth", action, "--home", home)
				if err == nil {
					t.Fatalf("%s accepted %s", action, kind)
				}
			}
		})
	}
}
func TestOperatorLoginInteractiveStreams(t *testing.T) {
	home, c := operatorHome(t)
	fake := filepath.Join(t.TempDir(), "interactive-node")
	script := "#!/bin/sh\nread answer\nprintf 'interactive:%s\\n' \"$answer\"\nprintf 'verification prompt\\n' >&2\n"
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c.Node = fake
	operatorWriteConfig(t, home, c)
	var out, diagnostic bytes.Buffer
	handled, err := operatorCommandIO([]string{"auth", "login", "--home", home}, strings.NewReader("owner-input\n"), &out, &diagnostic)
	if !handled || err != nil || out.String() != "interactive:owner-input\n" || diagnostic.String() != "verification prompt\n" {
		t.Fatalf("interactive streams: %v %v %q %q", handled, err, out.String(), diagnostic.String())
	}
}

func TestOperatorLoginFailureAndInvalidConfig(t *testing.T) {
	home, c := operatorHome(t)
	c.Node = filepath.Join(home, "missing-node")
	operatorWriteConfig(t, home, c)
	_, err, _, _ := operatorCall("auth", "login", "--home", home)
	if err == nil || !strings.Contains(err.Error(), "Codex login failed") {
		t.Fatal(err)
	}
	_, err, _, _ = operatorCall("auth", "login", "--provider", "anthropic", "--home", home)
	if err == nil || !strings.Contains(err.Error(), "Anthropic login failed") {
		t.Fatal(err)
	}
	c.Node = "node"
	c.Repository = "relative"
	operatorWriteConfig(t, home, c)
	_, err, _, _ = operatorCall("auth", "login", "--home", home)
	if err == nil {
		t.Fatal("relative repository accepted")
	}
}
