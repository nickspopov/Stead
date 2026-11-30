package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

// Run the real CLI environment filter and pinned Node readiness method only in
// child processes with a complete synthetic environment, never host credentials.
// No Complete call, login flow or HTTP is involved; stored logins are synthetic temp files.
func TestProviderEnvironmentAnthropicReadiness(t *testing.T) {
	if os.Getenv("STEAD_TEST_PROVIDER_ENV_CHILD") == "1" {
		env := providerEnvironment()
		forwarded := map[string]string{}
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			forwarded[key] = value
		}
		for _, key := range []string{"PATH", "HOME", "LANG", "TMPDIR", "SSL_CERT_FILE", "KIMI_API_KEY", "STEAD_AUTH_FILE", "ANTHROPIC_API_KEY"} {
			want, present := os.LookupEnv(key)
			got, included := forwarded[key]
			if included != present || got != want {
				t.Fatalf("environment forwarding mismatch for %s", key)
			}
			delete(forwarded, key)
		}
		if len(forwarded) != 0 {
			t.Fatal("unexpected variable passed the provider allowlist")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		bridge := &provider.Bridge{Node: os.Getenv("STEAD_TEST_NODE"), Script: os.Getenv("STEAD_TEST_BRIDGE"), AuthFile: os.Getenv("STEAD_TEST_AUTH_FILE"),
			Env: append(env, "STEAD_AUTH_LOCK_PYTHON="+os.Getenv("STEAD_TEST_LOCK_PYTHON"))}
		err := bridge.ValidateAuthorization(ctx, "anthropic", "claude-sonnet-4-6", "high")
		wantCode := os.Getenv("STEAD_TEST_ERROR_CODE")
		if wantCode == "" {
			if err != nil {
				t.Fatalf("synthetic local readiness failed: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "("+wantCode+")") {
			t.Fatalf("expected local readiness error %s, got %v", wantCode, err)
		}
		return
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable; pinned bridge readiness requires existing Node")
	}
	script, err := filepath.Abs("../../provider/bridge.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(script), "node_modules", "@earendil-works", "pi-ai", "package.json")); err != nil {
		t.Skip("existing pinned provider dependencies unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		if python, err = exec.LookPath("python3"); err != nil {
			t.Skip("Python unavailable; stored-login readiness needs the auth lock helper")
		}
	}
	authDir := filepath.Join(t.TempDir(), "auth")
	if err = os.Mkdir(authDir, 0700); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(authDir, "providers.json")
	expired := `{"version":1,"anthropic":{"type":"oauth","access":"sk-ant-oat01-SYNTHETIC","refresh":"sk-ant-ort01-SYNTHETIC","expires":0}}`
	if err = os.WriteFile(stored, []byte(expired), 0600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(authDir, "invalid.json")
	if err = os.WriteFile(invalid, []byte(`{"version":1,"anthropic":{"type":"oauth","access":"SYNTHETIC_API_LIKE","refresh":"r","expires":0}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		auth string
		env  []string
		code string
	}{
		{"absent", "", nil, "auth_required"},
		{"stored_login_local_only_even_expired", stored, nil, ""},
		{"stored_login_before_paid_key", stored, []string{"ANTHROPIC_API_KEY=SYNTHETIC_PAID_KEY"}, ""},
		{"invalid_store_no_paid_fallback", invalid, []string{"ANTHROPIC_API_KEY=SYNTHETIC_PAID_KEY"}, "auth_storage"},
		{"api_key", "", []string{"ANTHROPIC_API_KEY=SYNTHETIC_PAID_KEY"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestProviderEnvironmentAnthropicReadiness$", "-test.count=1")
			home := t.TempDir()
			cmd.Env = append([]string{
				"PATH=" + filepath.Dir(node), "HOME=" + home, "TMPDIR=" + home, "LANG=C",
				"SSL_CERT_FILE=" + filepath.Join(home, "synthetic-cert"),
				"KIMI_API_KEY=SYNTHETIC_KIMI", "STEAD_AUTH_FILE=" + filepath.Join(home, "nonexistent-auth"),
				"STEAD_TEST_PROVIDER_ENV_CHILD=1", "STEAD_TEST_NODE=" + node, "STEAD_TEST_BRIDGE=" + script,
				"STEAD_TEST_ERROR_CODE=" + tc.code, "STEAD_TEST_AUTH_FILE=" + tc.auth, "STEAD_TEST_LOCK_PYTHON=" + python,
				"SLACK_BOT_TOKEN=SYNTHETIC_SLACK", "SLACK_APP_TOKEN=SYNTHETIC_SLACK",
				"ANTHROPIC_AUTH_TOKEN=SYNTHETIC_UNSUPPORTED", "CLAUDE_CODE_OAUTH_TOKEN=SYNTHETIC_UNSUPPORTED",
				"ANTHROPIC_OAUTH_TOKEN=SYNTHETIC_UNSUPPORTED", "STEAD_ANTHROPIC_SUBSCRIPTION_EXPERIMENTAL=1",
				"ANTHROPIC_BASE_URL=https://invalid.example", "NODE_OPTIONS=--require=missing-synthetic-module",
				"UNRELATED_PRIVATE=SYNTHETIC_PRIVATE",
			}, tc.env...)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("isolated synthetic readiness: %v\n%s", err, output)
			}
		})
	}
}
