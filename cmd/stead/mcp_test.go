package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/service"
)

func mcpCLIHome(t *testing.T, servers map[string]mcp.ServerConfig) string {
	t.Helper()
	home := t.TempDir()
	data, err := json.Marshal(config{Provider: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if servers != nil {
		mcpCLIConfig(t, home, servers)
	}
	return home
}
func mcpCLIConfig(t *testing.T, home string, servers map[string]mcp.ServerConfig) {
	t.Helper()
	data, err := json.Marshal(mcp.Config{MCPServers: servers})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
func mcpCLICall(args ...string) (string, string, error) {
	var out, diag bytes.Buffer
	err := mcpCommandIO(context.Background(), args, &out, &diag, nil)
	return out.String(), diag.String(), err
}
func TestMCPCLIHelpAndArgumentErrors(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"login", "--help"}, {"config", "-h"}} {
		_, diag, err := mcpCLICall(args...)
		if err != nil || !strings.Contains(diag, "stead mcp") {
			t.Fatalf("help %v: %v %s", args, err, diag)
		}
	}
	for _, args := range [][]string{nil, {"unknown"}, {"list", "extra"}, {"login"}, {"list", "--bad"}, {"validate", "--server", "x"}} {
		if _, _, err := mcpCLICall(args...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	home := mcpCLIHome(t, nil)
	if out, _, err := mcpCLICall("validate", "--home", home); err != nil || !strings.Contains(out, "not verified") {
		t.Fatalf("empty validate %v %s", err, out)
	}
	if _, _, err := mcpCLICall("list", "--home", t.TempDir()); err == nil {
		t.Fatal("uninitialized home accepted")
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("bad private content"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mcpCLICall("list", "--home", home); err == nil || strings.Contains(err.Error(), "private content") {
		t.Fatalf("invalid home config %v", err)
	}
}
func TestMCPCLIInspectionDoesNotConnectOrReadCredentials(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.Error(w, "must not connect", 500) }))
	defer server.Close()
	secret := "synthetic-credential-do-not-echo"
	home := mcpCLIHome(t, map[string]mcp.ServerConfig{
		"web":   {Name: "Fixture", Transport: "http", URL: server.URL + "?token=" + secret, CredentialRef: "private"},
		"stdio": {Transport: "stdio", Command: "/does/not/exist", Args: []string{secret}, Env: map[string]string{"TOKEN": secret}},
	})
	auth := filepath.Join(home, "auth", "mcp")
	if err := os.MkdirAll(auth, 0700); err != nil {
		t.Fatal(err)
	}
	// This is intentionally not valid JSON. A metadata read must not deserialize it.
	if err := os.WriteFile(filepath.Join(auth, "private.json"), []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"list", "status", "config", "validate"} {
		out, diag, err := mcpCLICall(action, "--home", home)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if strings.Contains(out+diag, secret) {
			t.Fatal("secret-bearing config or credential echoed")
		}
		if action != "validate" {
			var result struct {
				Verified bool         `json:"remoteVerified"`
				Plugins  []mcp.Plugin `json:"plugins"`
			}
			if err := json.Unmarshal([]byte(out), &result); err != nil || result.Verified || len(result.Plugins) != 2 {
				t.Fatalf("unsafe metadata %s %v", out, err)
			}
			if result.Plugins[0].ID != "stdio" || result.Plugins[1].ConnectionStatus != "pending" {
				t.Fatalf("unexpected status %+v", result)
			}
		}
	}
	if requests.Load() != 0 {
		t.Fatal("metadata inspection initiated a handshake")
	}
	out, _, err := mcpCLICall("config", "--home", home, "--server", "web")
	if err != nil || !strings.Contains(out, "Fixture") {
		t.Fatalf("filter %v %s", err, out)
	}
	if _, _, err := mcpCLICall("status", "--home", home, "--server", "absent"); err == nil {
		t.Fatal("unknown server accepted")
	}
}
func TestMCPCLIUsesManagerValidationAndCatalogPagination(t *testing.T) {
	configs := map[string]mcp.ServerConfig{}
	for n := 0; n < 105; n++ {
		configs[fmt.Sprintf("server%03d", n)] = mcp.ServerConfig{Transport: "http", URL: "https://example.invalid/mcp"}
	}
	home := mcpCLIHome(t, configs)
	out, _, err := mcpCLICall("list", "--home", home)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Plugins []mcp.Plugin `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Plugins) != 105 {
		t.Fatalf("lost catalog pages %d %v", len(result.Plugins), err)
	}
	for _, action := range []string{"list", "validate", "config"} {
		mcpCLIConfig(t, home, map[string]mcp.ServerConfig{"bad": {Transport: "stdio", Command: "relative-private-secret"}})
		if _, _, err := mcpCLICall(action, "--home", home); err == nil || strings.Contains(err.Error(), "relative-private-secret") {
			t.Fatalf("manager validation not reused %v", err)
		}
	}
}
func TestMCPCLILoginUsesHomeLockAndReleasesOnFailure(t *testing.T) {
	home := mcpCLIHome(t, map[string]mcp.ServerConfig{"fixture": {Transport: "stdio", Command: "/does/not/exist"}})
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	// Read-only local inspection is safe alongside the runtime lock.
	if _, _, err := mcpCLICall("list", "--home", home); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mcpCLICall("login", "--home", home, "--server", "fixture"); err == nil || !strings.Contains(err.Error(), "idle home") {
		t.Fatalf("concurrent login %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	called := false
	var out, diag bytes.Buffer
	err = mcpCommandIO(context.Background(), []string{"login", "--home", home, "--server", "fixture"}, &out, &diag, func(string) error { called = true; return nil })
	var safe *mcp.Error
	if !errors.As(err, &safe) || safe.Kind != "McpConfigError" || called || out.Len() != 0 {
		t.Fatalf("invalid login side effects %v %s %t", err, out.String(), called)
	}
	unlocked, err := service.Acquire(home)
	if err != nil {
		t.Fatalf("login leaked home ownership: %v", err)
	}
	defer unlocked.Close()
}
func TestMCPCLILoginDoesNotInventOAuthCredentials(t *testing.T) {
	fixture := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return fixture }, nil))
	defer server.Close()
	home := mcpCLIHome(t, map[string]mcp.ServerConfig{"fixture": {Transport: "http", URL: server.URL, CredentialRef: "fixture"}})
	var out, diag bytes.Buffer
	called := false
	err := mcpCommandIO(context.Background(), []string{"login", "--home", home, "--server", "fixture"}, &out, &diag, func(string) error { called = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "OAuth authorization challenge") || called || out.Len() != 0 {
		t.Fatalf("false login success %v %s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "auth", "mcp", "fixture.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invented credentials: %v", err)
	}
}
func TestMCPBrowserCommandHasNoShellAndSafeURLs(t *testing.T) {
	raw := "https://example.invalid/authorize?state=synthetic&scope=read;echo+no"
	for _, platform := range []string{"darwin", "linux"} {
		command, args, err := mcpBrowserCommand(platform, raw)
		if err != nil || len(args) != 1 || args[0] != raw || (command != "/usr/bin/open" && command != "xdg-open") {
			t.Fatalf("unsafe opener %s %q %v %v", platform, command, args, err)
		}
	}
	for _, raw := range []string{"file:///secret", "javascript:alert(1)", "http://remote.invalid/oauth", "https://user:secret@example.invalid", "https://example.invalid/#private"} {
		if _, _, err := mcpBrowserCommand("darwin", raw); err == nil || strings.Contains(err.Error(), raw) {
			t.Fatalf("unsafe URL accepted or echoed: %v", err)
		}
	}
	if _, _, err := mcpBrowserCommand("unsupported", "https://example.invalid"); err == nil {
		t.Fatal("unsupported platform accepted")
	}
}

func TestMCPShowURLNotToACharacterDeviceThatIsNoTerminal(t *testing.T) {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if err = mcpShowURL("https://example.invalid/authorize?state=synthetic", null); err == nil {
		t.Fatal("URL shown to /dev/null")
	}
}

func TestMCPShowURLOnlyToATerminal(t *testing.T) {
	captured, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer captured.Close()
	raw := "https://example.invalid/authorize?state=synthetic"
	if err = mcpShowURL(raw, captured); err == nil {
		t.Fatal("URL shown to a non-terminal")
	}
	data, _ := os.ReadFile(captured.Name())
	if strings.Contains(string(data), "synthetic") || !strings.Contains(string(data), "--device") {
		t.Fatalf("unsafe or unhelpful headless message %q", data)
	}
}

func TestMCPCLIDevicePresentationUsesOnlySafeFields(t *testing.T) {
	prompt := mcp.DevicePrompt{UserCode: "ABCD-EFGH", VerificationURI: "https://example.invalid/device", VerificationURIComplete: "https://example.invalid/device?user_code=ABCD-EFGH", ExpiresIn: 300}
	var out, diag bytes.Buffer
	opened := ""
	err := mcpPresentDevice(prompt, &out, &diag, func(raw string) error { opened = raw; return errors.New("synthetic-private-opener-diagnostic") })
	if err != nil || opened != prompt.VerificationURIComplete {
		t.Fatalf("device presenter %v %q", err, opened)
	}
	if !strings.Contains(out.String(), prompt.UserCode) || !strings.Contains(out.String(), prompt.VerificationURI) || strings.Contains(out.String(), "user_code=") {
		t.Fatalf("unsafe prompt %s", out.String())
	}
	if !strings.Contains(diag.String(), "manually") || strings.Contains(diag.String(), "synthetic-private") {
		t.Fatalf("unsafe diagnostic %s", diag.String())
	}
	out.Reset()
	diag.Reset()
	prompt.VerificationURIComplete = ""
	if err := mcpPresentDevice(prompt, &out, &diag, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mcpCLICall("list", "--device"); err == nil {
		t.Fatal("device flag accepted for non-login")
	}
}
func TestMCPCLIDeviceLoginRequiresExplicitOwnerEndpoints(t *testing.T) {
	home := mcpCLIHome(t, map[string]mcp.ServerConfig{"fixture": {Transport: "http", URL: "https://example.invalid/mcp", CredentialRef: "fixture"}})
	out, diag, err := mcpCLICall("login", "--device", "--server", "fixture", "--home", home)
	if err == nil || out != "" || diag != "" {
		t.Fatalf("device login without owner endpoints %v %q %q", err, out, diag)
	}
	lock, err := service.Acquire(home)
	if err != nil {
		t.Fatalf("device login leaked owner lock: %v", err)
	}
	defer lock.Close()
}
