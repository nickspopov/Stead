package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Every exported method of App is callable from page JavaScript. The list is
// the security boundary: no shell, eval, arbitrary file or generic request call;
// OpenURL accepts only validated http/https links (open_test.go); OpenFile and
// RevealFile only files the daemon serves from its artifact directory.
func TestBoundMethodsAreTheApprovedSet(t *testing.T) {
	approved := []string{
		"ArchiveProfile", "Board", "BoardAction", "CancelAgent", "CancelQueued", "ChooseAttachments", "ChooseDirectory", "ChooseHome", "Content", "Context", "Conversations",
		"CreateConversation", "CreateProfile", "History", "HistoryAfter", "Home", "HostResources", "Info", "JobControl", "Jobs", "Kernel",
		"MCPConnections", "MCPTools", "MemoryFile", "MemorySearch", "MemoryTree", "Model", "Models", "Occurrences",
		"OpenFile", "OpenURL", "ProfileLifecycle", "ProfileShells", "ProfileWork", "Profiles", "Receipt", "RemoveAttachment", "RenameProfile", "RequestCompaction", "RevealArtifact", "RevealFile", "RunEvents",
		"Runtime", "Search", "SetBoardState", "SetModel", "ShellTail", "Shells", "Skill", "Skills", "Snapshot",
		"StageClipboardFile", "StageDropped", "Stop", "Submit", "Timings", "Work",
	}
	var bound []string
	typ := reflect.TypeOf(&App{})
	for i := 0; i < typ.NumMethod(); i++ {
		bound = append(bound, typ.Method(i).Name)
	}
	sort.Strings(bound)
	if !reflect.DeepEqual(bound, approved) {
		t.Fatalf("bound methods changed:\n got %v\nwant %v", bound, approved)
	}
}

func TestPageErrorKeepsServerCodeAndMarksTransportRetryable(t *testing.T) {
	var got localapi.Error
	server := &localclient.Error{Status: 409, Code: localapi.CodeStaleTarget, Message: "run finished", Details: map[string]string{"current_status": "completed"}}
	if err := json.Unmarshal([]byte(pageError(server).Error()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Code != localapi.CodeStaleTarget || got.Retryable || got.Details["current_status"] != "completed" {
		t.Fatalf("server error mapped to %+v", got)
	}
	got = localapi.Error{}
	if err := json.Unmarshal([]byte(pageError(errors.New("connection refused")).Error()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Code != localapi.CodeUnavailable || !got.Retryable {
		t.Fatalf("transport error mapped to %+v", got)
	}
}

func TestResolveHomeTellsRootsHomesAndProfileDirectories(t *testing.T) {
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if _, err := resolveHome(dir); err == nil {
		t.Fatal("accepted a directory without host.json or config.json")
	}
	root, home := filepath.Join(dir, "root"), filepath.Join(dir, "home")
	write(filepath.Join(root, "host.json"))
	write(filepath.Join(root, "agents", "kira", "config.json"))
	write(filepath.Join(home, "config.json"))
	for _, c := range []struct {
		dir  string
		want target
	}{
		{root, target{dir: root, root: true}},
		{filepath.Join(root, "agents", "kira"), target{dir: root, root: true, profile: "kira"}},
		{home, target{dir: home}},
	} {
		if got, err := resolveHome(c.dir); err != nil || got != c.want {
			t.Fatalf("resolveHome(%s) = %+v, %v; want %+v", c.dir, got, err, c.want)
		}
	}
}

// The window starts without a client when no home is known and says so,
// instead of guessing a home.
func TestNoHomeMeansNoClient(t *testing.T) {
	app := newApp("", filepath.Join(t.TempDir(), "missing"))
	if _, err := app.Info(); err == nil {
		t.Fatal("Info without a home succeeded")
	}
	if state := app.Home(); state.Home != "" || state.Error == "" {
		t.Fatalf("Home() = %+v", state)
	}
}
