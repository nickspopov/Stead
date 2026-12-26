package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/service"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Every exported method of App is callable from page JavaScript. The list is
// the security boundary: no shell, eval, arbitrary file or generic request call;
// OpenURL accepts only validated http/https links (open_test.go); OpenFile and
// RevealFile only files the daemon serves from its artifact directory.
func TestBoundMethodsAreTheApprovedSet(t *testing.T) {
	approved := []string{
		"AnswerBoardAccess", "AppendVoice", "ArchiveProfile", "AttachHome", "Board", "BoardAction", "BoardData", "BoardFiles", "Boards", "CancelAgent", "CancelQueued", "CancelSignIn", "Chat", "ChatAfter", "ChatAround", "ChooseAttachments", "ChooseDirectory", "ChooseFiles", "ChooseHome",
		"Content", "Context", "ContextSizes", "Conversations", "CreateConversation", "CreateProfile", "GoalCommand", "GoalEdit", "History", "HistoryAfter", "Home", "HostResources", "ImportPins", "Info",
		"JobControl", "Jobs", "Kernel", "KnownHomes", "MCPConnections", "MCPTools", "MemoryFile", "MemoryHistory", "MemorySearch", "MemoryStats", "MemoryTree", "MemoryVersion",
		"Model", "Models", "NativeConnectors", "NativeTools", "NotificationStatus", "Occurrences", "OpenBoardURL", "OpenBoardWindow", "OpenFile", "OpenSignIn", "OpenURL", "OwnerInstructions", "PinBoard", "PinConversation", "PreviewVoice", "ProfileLifecycle", "ProfileShells", "ProfileWork", "Profiles",
		"ReadingChat", "Receipt", "ReminderDone", "ReminderKickOff", "ReminderSnooze", "RemoveAttachment", "RemoveVoiceKey", "RenameConversation", "RenameProfile", "RequestCompaction", "Resident", "ResidentCreate",
		"ResidentDefaults", "ResidentHeartbeat", "ResidentInspection", "ResidentMode", "ResidentSave", "ResidentSettings", "ResidentVoicePreview", "RevealArtifact", "RevealFile", "RunEvents", "Runtime", "SaveOwnerInstructions",
		"Search", "Seen", "SetBoardState", "SetBoardWindowPrefs", "SetContextSize", "SetConversationBackground", "SetDefaultModel", "SetModel", "SetNativeTool", "SetNotificationPreviews", "SetNotifications", "SetVoice", "SetVoiceKey", "ShellTail", "Shells", "SignIn", "Skill", "Skills", "Snapshot",
		"StageClipboardFile", "StageDropped", "StartSignIn", "Stop", "Submit", "SubmitGoal", "SubmitResident", "SubmitVoice", "SwitchMCP", "Timings", "VoiceHistory", "VoiceSession", "VoiceSettings", "Work",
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

// KnownHomes offers the remembered choice, $STEAD_ROOT and the homes under
// ~/.stead (no host.json there) once each; AttachHome takes only those, and
// ChooseHome opens the dialog at ~/.stead with hidden files shown.
func TestKnownHomesAttachAndChooseDialog(t *testing.T) {
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	user := t.TempDir()
	t.Setenv("HOME", user)
	stead := filepath.Join(user, ".stead")
	write(filepath.Join(stead, "agents", "default", "config.json"))
	write(filepath.Join(stead, "agents", "kira", "config.json"))
	root := filepath.Join(t.TempDir(), "root")
	write(filepath.Join(root, "host.json"))
	t.Setenv("STEAD_ROOT", root)
	remembered := filepath.Join(t.TempDir(), "remembered")
	// Not canonical: "last used" compares resolved paths.
	if err := os.WriteFile(remembered, []byte(stead+"/agents/./kira/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app := newApp("", remembered)
	app.ctx = context.Background()
	app.emit = func(Update) {}
	want := []KnownHome{
		{Path: filepath.Join(stead, "agents", "kira"), Remembered: true},
		{Path: root, Root: true},
		{Path: filepath.Join(stead, "agents", "default")},
	}
	if got := app.KnownHomes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("KnownHomes() = %+v\nwant %+v", got, want)
	}
	if _, err := app.AttachHome(t.TempDir()); err == nil || !strings.Contains(err.Error(), localapi.CodeInvalidRequest) {
		t.Fatalf("AttachHome(unknown) = %v", err)
	}
	// No daemon runs at root: attach fails, but the choice is remembered.
	if state, err := app.AttachHome(root); err != nil || state.Home != root || !state.Root || state.Error == "" {
		t.Fatalf("AttachHome(root) = %+v, %v", state, err)
	}
	if socket, err := service.SocketPath(root); err == nil {
		t.Cleanup(func() { os.RemoveAll(filepath.Dir(socket)) })
	}
	if app.rememberedHome() != root {
		t.Fatalf("remembered %q, want %q", app.rememberedHome(), root)
	}

	var asked runtime.OpenDialogOptions
	previous := chooseDir
	chooseDir = func(_ context.Context, options runtime.OpenDialogOptions) (string, error) {
		asked = options
		return "", nil
	}
	t.Cleanup(func() { chooseDir = previous })
	if state, err := app.ChooseHome(); err != nil || state.Home != root {
		t.Fatalf("cancelled ChooseHome = %+v, %v", state, err)
	}
	if asked.DefaultDirectory != stead || !asked.ShowHiddenFiles {
		t.Fatalf("dialog options %+v", asked)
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
