package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

type fakeBoardWindowDriver struct {
	mu          sync.Mutex
	allow       bool
	opened      []uint64
	focused     []uint64
	closed      []uint64
	prefs       map[uint64][]string
	alwaysOnTop map[uint64][]bool
	evals       map[uint64][]string
	onEval      func(id uint64, script string)
	onOpen      func(id uint64)
}

func newFakeBoardWindowDriver(allow bool) *fakeBoardWindowDriver {
	return &fakeBoardWindowDriver{
		allow:       allow,
		prefs:       make(map[uint64][]string),
		alwaysOnTop: make(map[uint64][]bool),
		evals:       make(map[uint64][]string),
	}
}

func (f *fakeBoardWindowDriver) supported() bool { return f.allow }

func (f *fakeBoardWindowDriver) open(id uint64, targetURL, title, prefsJSON string) error {
	f.mu.Lock()
	f.opened = append(f.opened, id)
	cb := f.onOpen
	f.mu.Unlock()
	if cb != nil {
		cb(id)
	}
	return nil
}

func (f *fakeBoardWindowDriver) focus(id uint64) {
	f.mu.Lock()
	f.focused = append(f.focused, id)
	f.mu.Unlock()
}

func (f *fakeBoardWindowDriver) setPrefs(id uint64, prefsJSON string) {
	f.mu.Lock()
	f.prefs[id] = append(f.prefs[id], prefsJSON)
	f.mu.Unlock()
}

func (f *fakeBoardWindowDriver) setAlwaysOnTop(id uint64, on bool) {
	f.mu.Lock()
	f.alwaysOnTop[id] = append(f.alwaysOnTop[id], on)
	f.mu.Unlock()
}

func (f *fakeBoardWindowDriver) evalJS(id uint64, script string) {
	f.mu.Lock()
	f.evals[id] = append(f.evals[id], script)
	cb := f.onEval
	f.mu.Unlock()
	if cb != nil {
		cb(id, script)
	}
}

func (f *fakeBoardWindowDriver) close(id uint64) {
	f.mu.Lock()
	f.closed = append(f.closed, id)
	f.mu.Unlock()
}

func (f *fakeBoardWindowDriver) lastEval(id uint64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.evals[id]
	if len(list) == 0 {
		return ""
	}
	return list[len(list)-1]
}

func serveFakeDaemon(t *testing.T, handler http.Handler) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket, err := service.SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return home
}

func newTestAppWithFakeDaemon(t *testing.T, handler http.Handler) (*App, *fakeBoardWindowDriver, string) {
	t.Helper()
	home := serveFakeDaemon(t, handler)
	app := newApp(home, filepath.Join(t.TempDir(), "home"))
	driver := newFakeBoardWindowDriver(true)
	app.boardWindows = newBoardWindowManager(driver)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		app.shutdown(ctx)
		cancel()
	})
	app.ctx = ctx
	app.emit = func(Update) {}
	if err := app.attach(home); err != nil {
		t.Fatalf("attach: %v", err)
	}
	return app, driver, home
}

func parseRPCReply(t *testing.T, script string) (id int64, ok bool, payload string) {
	t.Helper()
	const prefix = "window.__steadBoardReply&&window.__steadBoardReply("
	if !strings.HasPrefix(script, prefix) || !strings.HasSuffix(script, ");") {
		t.Fatalf("unexpected reply script: %q", script)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(script, prefix), ");")
	i1 := strings.IndexByte(inner, ',')
	i2 := strings.IndexByte(inner[i1+1:], ',')
	if i1 < 0 || i2 < 0 {
		t.Fatalf("malformed reply args: %q", inner)
	}
	i2 += i1 + 1
	_, _ = fmt.Sscanf(inner[:i1], "%d", &id)
	ok = inner[i1+1:i2] == "true"
	payload = inner[i2+1:]
	return id, ok, payload
}

func TestBoardWindowAllowlistAndScopePinning(t *testing.T) {
	var seenMediaPost []byte
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(localapi.ProfileList{
			Profiles: []localapi.Profile{{ID: "default", Name: "Default"}, {ID: "secret", Name: "Secret"}},
		})
	})
	mux.HandleFunc("/v1/profiles/default/boards/global:ops", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(localapi.Board{Scope: "global:ops", Title: "Ops", Revision: 3, HTML: "<p>hi</p>"})
	})
	mux.HandleFunc("/v1/profiles/default/boards/global:ops/media", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			seenMediaPost, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("media-ok"))
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)

	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{Appearance: "dark", TextSize: 16}); err != nil {
		t.Fatalf("OpenBoardWindow: %v", err)
	}
	winID := driver.opened[0]

	// Disallowed method refused in Go.
	app.boardWindows.acceptRPC(app, winID, `{"id":1,"method":"Submit","args":["default","c1","hi","r1"]}`)()
	_, ok, payload := parseRPCReply(t, driver.lastEval(winID))
	if ok || !strings.Contains(payload, localapi.CodeForbidden) {
		t.Fatalf("Submit should be forbidden, got ok=%v payload=%s", ok, payload)
	}

	// Foreign profile and foreign scope refused in Go across board methods.
	for _, msg := range []string{
		`{"id":2,"method":"Board","args":["secret","global:ops"]}`,
		`{"id":3,"method":"Board","args":["default","global:other"]}`,
		`{"id":4,"method":"BoardData","args":["default","global:other",1,false]}`,
		`{"id":5,"method":"SetBoardState","args":["secret","global:ops",1,{}]}`,
		`{"id":6,"method":"BoardAction","args":["default","conv-1","req1",1,"go",{}]}`,
		`{"id":7,"method":"BoardFiles","args":["secret","global:ops",1,"g1","list",{}]}`,
		`{"id":8,"method":"AnswerBoardAccess","args":["default","global:other","a1","allow"]}`,
	} {
		app.boardWindows.acceptRPC(app, winID, msg)()
		_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
		if ok || !strings.Contains(payload, localapi.CodeForbidden) {
			t.Fatalf("expected forbidden for %s, got ok=%v payload=%s", msg, ok, payload)
		}
	}

	// Wire validation: bad arg types, non-object state, oversized message.
	app.boardWindows.acceptRPC(app, winID, `{"id":9,"method":"SetBoardState","args":["default","global:ops",1,"not-an-object"]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if ok || !strings.Contains(payload, localapi.CodeInvalidRequest) {
		t.Fatalf("expected invalid_request for non-object state, got ok=%v payload=%s", ok, payload)
	}
	// Oversized or malformed RPC with an id MUST still reply with an error (never hang the bridge).
	app.boardWindows.acceptRPC(app, winID, `{"id":99,"method":"SetBoardState","pad":"`+strings.Repeat("a", maxBoardRPCBytes)+`"}`)()
	rid, ok, payload := parseRPCReply(t, driver.lastEval(winID))
	if rid != 99 || ok || !strings.Contains(payload, localapi.CodeInvalidRequest) {
		t.Fatalf("oversized RPC with id should reply with error, got id=%d ok=%v payload=%s", rid, ok, payload)
	}
	app.boardWindows.acceptRPC(app, winID, `{"id":100,"method":`)()
	rid, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if rid != 100 || ok || !strings.Contains(payload, localapi.CodeInvalidRequest) {
		t.Fatalf("malformed RPC with id should reply with error, got id=%d ok=%v payload=%s", rid, ok, payload)
	}
	evalCountBefore := len(driver.evals[winID])
	app.boardWindows.acceptRPC(app, winID, `{"id":0,"method":"Home","args":[]}`)()
	if len(driver.evals[winID]) != evalCountBefore {
		t.Fatalf("id=0 RPC should be dropped silently")
	}

	// Profiles is filtered to only this window's profile.
	app.boardWindows.acceptRPC(app, winID, `{"id":10,"method":"Profiles","args":[]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || !strings.Contains(payload, `"default"`) || strings.Contains(payload, `"secret"`) {
		t.Fatalf("Profiles must return only default, got ok=%v payload=%s", ok, payload)
	}

	// Own board succeeds.
	app.boardWindows.acceptRPC(app, winID, `{"id":11,"method":"Board","args":["default","global:ops"]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || !strings.Contains(payload, `"Ops"`) {
		t.Fatalf("own Board should succeed, got ok=%v payload=%s", ok, payload)
	}

	// OpenBoardURL goes through confirmation hook.
	origConfirm, origOpen := confirmOpen, openBrowser
	t.Cleanup(func() { confirmOpen, openBrowser = origConfirm, origOpen })
	var confirmedURL, openedURL string
	confirmOpen = func(_ context.Context, target string) (bool, error) { confirmedURL = target; return true, nil }
	openBrowser = func(_ context.Context, target string) { openedURL = target }
	app.boardWindows.acceptRPC(app, winID, `{"id":12,"method":"OpenBoardURL","args":["https://example.com/a"]}`)()
	_, ok, _ = parseRPCReply(t, driver.lastEval(winID))
	if !ok || confirmedURL != "https://example.com/a" || openedURL != "https://example.com/a" {
		t.Fatalf("OpenBoardURL failed: ok=%v confirmed=%q opened=%q", ok, confirmedURL, openedURL)
	}

	// Custom scheme serves own media POST & blocks foreign profile/scope/artifacts.
	gen := app.Home().Generation
	ownMedia := fmt.Sprintf("stead-board://board/media/%d/default/boards/global%%3Aops/media?revision=3&grant=g1&path=a.png", gen)
	status, _, body := app.boardWindows.serveRequest(app, winID, http.MethodPost, ownMedia, []byte("png-bytes"))
	if status != http.StatusOK || string(body) != "media-ok" || string(seenMediaPost) != "png-bytes" {
		t.Fatalf("own media POST failed: status=%d body=%q seen=%q", status, body, seenMediaPost)
	}
	for _, bad := range []string{
		fmt.Sprintf("stead-board://board/media/%d/secret/boards/global%%3Aops/media", gen),
		fmt.Sprintf("stead-board://board/media/%d/default/boards/global%%3Aother/media", gen),
		fmt.Sprintf("stead-board://board/media/%d/default/artifacts/1", gen),
		"https://evil.example/board-window.html",
	} {
		st, _, _ := app.boardWindows.serveRequest(app, winID, http.MethodGet, bad, nil)
		if st != http.StatusForbidden {
			t.Fatalf("expected 403 for %s, got %d", bad, st)
		}
	}
	// Built asset served on GET, refused on POST and traversal.
	st, hdrs, html := app.boardWindows.serveRequest(app, winID, http.MethodGet, "stead-board://board/board-window.html", nil)
	if st != http.StatusOK || hdrs["X-Content-Type-Options"] != "nosniff" || !strings.Contains(string(html), "stead-board://board/board.html") {
		t.Fatalf("asset serve failed: status=%d hdrs=%v", st, hdrs)
	}
	if st, _, _ = app.boardWindows.serveRequest(app, winID, http.MethodPost, "stead-board://board/board-window.html", nil); st != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST asset, got %d", st)
	}
	if st, _, _ = app.boardWindows.serveRequest(app, winID, http.MethodGet, "stead-board://board/../go.mod", nil); st != http.StatusNotFound {
		t.Fatalf("expected 404 on traversal, got %d", st)
	}
}

func TestBoardWindowDedupCloseHomeSwitchAndUnsupported(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)

	if !app.Home().BoardWindows {
		t.Fatal("expected Home().BoardWindows=true for supported driver")
	}
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{Appearance: "light", TextSize: 14}); err != nil {
		t.Fatal(err)
	}
	// Second open for same (profile, scope) focuses instead of opening a second window.
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{Appearance: "dark", TextSize: 16}); err != nil {
		t.Fatal(err)
	}
	if len(driver.opened) != 1 || len(driver.focused) != 1 || driver.focused[0] != driver.opened[0] {
		t.Fatalf("dedup failed: opened=%v focused=%v", driver.opened, driver.focused)
	}

	// Non-global scope rejected.
	if err := app.OpenBoardWindow("default", "conv-123", BoardWindowPrefs{}); err == nil {
		t.Fatal("expected error for conversation-scoped board")
	}

	// Close removes from map so next open creates a new window.
	firstID := driver.opened[0]
	app.boardWindows.onClosed(firstID)
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	if len(driver.opened) != 2 {
		t.Fatalf("expected reopen after close, opened=%v", driver.opened)
	}

	// Home switch (attach) closes all open board windows.
	home2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(home2, "config.json"), []byte("{}"), 0o600)
	_ = app.attach(home2)
	if len(driver.closed) != 1 || driver.closed[0] != driver.opened[1] {
		t.Fatalf("attach should close open board windows, closed=%v", driver.closed)
	}

	// Unsupported platform hides capability and rejects OpenBoardWindow.
	app.boardWindows = newBoardWindowManager(newFakeBoardWindowDriver(false))
	if app.Home().BoardWindows {
		t.Fatal("expected Home().BoardWindows=false on unsupported platform")
	}
	if err := app.OpenBoardWindow("default", "global", BoardWindowPrefs{}); err == nil {
		t.Fatal("expected error on unsupported platform")
	}
}

func TestBoardWindowBroadcastAndConcurrentClose(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)

	_ = app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{})
	_ = app.OpenBoardWindow("other", "global:ops", BoardWindowPrefs{})
	w1, w2 := driver.opened[0], driver.opened[1]

	gen := app.Home().Generation
	broadcast := func(u Update) {
		ids, script := app.boardWindows.prepareBroadcast(u)
		app.boardWindows.deliver(ids, script)
	}

	// Event of an older generation never targets a window of the current generation.
	broadcast(Update{Generation: gen - 1, State: "connected"})
	if len(driver.evals[w1]) != 0 || len(driver.evals[w2]) != 0 {
		t.Fatalf("stale generation event should be dropped: w1=%d w2=%d", len(driver.evals[w1]), len(driver.evals[w2]))
	}

	// Stale generation open() is refused.
	if err := app.boardWindows.open(gen-1, "default", "global:other", BoardWindowPrefs{}); err == nil || !strings.Contains(err.Error(), codeStaleGeneration) {
		t.Fatalf("expected stale_generation on old gen open, got %v", err)
	}

	// board.changed for default/global:ops reaches only w1.
	broadcast(Update{
		Generation: gen,
		ProfileID:  "default",
		Event:      &localapi.Event{Kind: localapi.EventBoardChanged, ProfileID: "default", Payload: json.RawMessage(`{"scope":"global:ops"}`)},
	})
	if len(driver.evals[w1]) != 1 || len(driver.evals[w2]) != 0 {
		t.Fatalf("board.changed routing wrong: w1=%d w2=%d", len(driver.evals[w1]), len(driver.evals[w2]))
	}

	// Connection state reaches both windows.
	broadcast(Update{Generation: gen, State: "connected"})
	if len(driver.evals[w1]) != 2 || len(driver.evals[w2]) != 1 {
		t.Fatalf("connection state should reach both windows: w1=%d w2=%d", len(driver.evals[w1]), len(driver.evals[w2]))
	}

	// Concurrent broadcast + RPC + closeAll under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				broadcast(Update{Generation: gen, State: "connected"})
				app.boardWindows.acceptRPC(app, w1, `{"id":1,"method":"Home","args":[]}`)()
				if j == 10 && n == 0 {
					app.boardWindows.onClosed(w1)
				}
				if j == 15 && n == 1 {
					app.boardWindows.shutdown()
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestBoardWindowMinimizationPinAndOpenRace(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(localapi.ProfileList{
			Profiles: []localapi.Profile{{ID: "default", Name: "SecretName"}},
		})
	})
	app, driver, home := newTestAppWithFakeDaemon(t, mux)

	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	winID := driver.opened[0]

	// N5: Home does not leak filesystem path; Profiles strips metadata and never serializes null.
	app.boardWindows.acceptRPC(app, winID, `{"id":1,"method":"Home","args":[]}`)()
	_, ok, payload := parseRPCReply(t, driver.lastEval(winID))
	if !ok || strings.Contains(payload, home) || !strings.Contains(payload, `"connected"`) {
		t.Fatalf("Home leaked path or missed marker: ok=%v payload=%s", ok, payload)
	}
	app.boardWindows.acceptRPC(app, winID, `{"id":2,"method":"Profiles","args":[]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || strings.Contains(payload, "SecretName") || !strings.Contains(payload, `"default"`) {
		t.Fatalf("Profiles leaked metadata: ok=%v payload=%s", ok, payload)
	}
	// Missing profile serializes as [] (not null).
	if err := app.OpenBoardWindow("ghost", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	ghostID := driver.opened[1]
	app.boardWindows.acceptRPC(app, ghostID, `{"id":3,"method":"Profiles","args":[]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(ghostID))
	if !ok || !strings.Contains(payload, `"profiles":[]`) {
		t.Fatalf("absent profile must serialize as [], got ok=%v payload=%s", ok, payload)
	}

	// Keep on top (WindowAlwaysOnTop): starts false, toggles true/false, persists across reload read.
	app.boardWindows.acceptRPC(app, winID, `{"id":4,"method":"WindowAlwaysOnTop","args":[]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || payload != "false" {
		t.Fatalf("expected initial alwaysOnTop=false, got ok=%v payload=%s", ok, payload)
	}
	app.boardWindows.acceptRPC(app, winID, `{"id":5,"method":"WindowAlwaysOnTop","args":[true]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || payload != "true" || len(driver.alwaysOnTop[winID]) != 1 || !driver.alwaysOnTop[winID][0] {
		t.Fatalf("setAlwaysOnTop(true) failed: ok=%v payload=%s calls=%v", ok, payload, driver.alwaysOnTop[winID])
	}
	app.boardWindows.acceptRPC(app, winID, `{"id":6,"method":"WindowAlwaysOnTop","args":[]}`)()
	_, ok, payload = parseRPCReply(t, driver.lastEval(winID))
	if !ok || payload != "true" {
		t.Fatalf("reload read of alwaysOnTop should stay true, got ok=%v payload=%s", ok, payload)
	}

	// N4: SetBoardWindowPrefs uses dedicated driver.setPrefs, not evalJS.
	evalBefore := len(driver.evals[winID])
	app.SetBoardWindowPrefs(BoardWindowPrefs{Appearance: "dark", TextSize: 16})
	if len(driver.prefs[winID]) == 0 || len(driver.evals[winID]) != evalBefore {
		t.Fatalf("SetBoardWindowPrefs should use driver.setPrefs: prefs=%v evals=%d", driver.prefs[winID], len(driver.evals[winID]))
	}

	// N1: draining during driver.open closes the just-queued window; shutdown blocks new opens.
	driver.onOpen = func(id uint64) {
		app.boardWindows.setGeneration(app.Home().Generation + 1)
	}
	if err := app.OpenBoardWindow("default", "global:race", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	driver.onOpen = nil
	racedID := driver.opened[len(driver.opened)-1]
	foundClose := false
	for _, cid := range driver.closed {
		if cid == racedID {
			foundClose = true
		}
	}
	if !foundClose {
		t.Fatalf("raced open was not closed after drain: closed=%v racedID=%d", driver.closed, racedID)
	}
	app.boardWindows.shutdown()
	if err := app.OpenBoardWindow("default", "global:after", BoardWindowPrefs{}); err == nil {
		t.Fatal("open after shutdown must be refused")
	}
}

func TestBoardWindowMutationBlockedAcrossHomeSwitch(t *testing.T) {
	var home2StateWrites int
	makeMux := func(onWrite func()) *http.ServeMux {
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		})
		mux.HandleFunc("/v1/profiles/default/boards/global:ops/state", func(w http.ResponseWriter, r *http.Request) {
			if onWrite != nil {
				onWrite()
			}
			w.WriteHeader(http.StatusNoContent)
		})
		return mux
	}
	app, driver, _ := newTestAppWithFakeDaemon(t, makeMux(nil))
	home2 := serveFakeDaemon(t, makeMux(func() { home2StateWrites++ }))

	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	winID := driver.opened[0]

	entered := make(chan struct{})
	resume := make(chan struct{})
	app.boardWindows.beforeDispatch = func() {
		close(entered)
		<-resume
	}

	done := make(chan struct{})
	go func() {
		app.boardWindows.acceptRPC(app, winID, `{"id":77,"method":"SetBoardState","args":["default","global:ops",3,{"x":1}]}`)()
		close(done)
	}()

	<-entered
	// Switch to home2 while the RPC goroutine is paused between lookup and dispatch.
	if err := app.attach(home2); err != nil {
		t.Fatalf("attach home2: %v", err)
	}
	close(resume)
	<-done

	if home2StateWrites != 0 {
		t.Fatalf("old window mutation landed in newly attached home2: writes=%d", home2StateWrites)
	}
}

func TestBoardWindowLastSaveSurvivesItsClose(t *testing.T) {
	writes := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles/default/boards/global:ops/state", func(w http.ResponseWriter, r *http.Request) {
		writes++
		w.WriteHeader(http.StatusNoContent)
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	winID := driver.opened[0]
	run := app.boardWindows.acceptRPC(app, winID, `{"id":78,"method":"SetBoardState","args":["default","global:ops",3,{"x":1}]}`)
	app.boardWindows.onClosed(winID)
	run()
	if writes != 1 {
		t.Fatalf("the save sent before the close reached the daemon %d times, want 1", writes)
	}
}

func TestBoardWindowSaveOrderAcrossClose(t *testing.T) {
	var (
		mu       sync.Mutex
		received []string
		firstIn  = make(chan struct{})
		release1 = make(chan struct{})
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	mux.HandleFunc("/v1/profiles/default/boards/global:ops/state", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s := strings.TrimSpace(string(b))
		if strings.Contains(s, `"v":1`) {
			close(firstIn)
			<-release1
		}
		mu.Lock()
		received = append(received, s)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	winID := driver.opened[0]

	run1 := app.boardWindows.acceptRPC(app, winID, `{"id":1,"method":"SetBoardState","args":["default","global:ops",3,{"v":1}]}`)
	run2 := app.boardWindows.acceptRPC(app, winID, `{"id":2,"method":"SetBoardState","args":["default","global:ops",3,{"v":2}]}`)
	// Window closes right after accepting save 2.
	app.boardWindows.onClosed(winID)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); run1() }()
	<-firstIn
	go func() { defer wg.Done(); run2() }()
	// Give run2 a chance to race ahead if chaining were broken.
	time.Sleep(15 * time.Millisecond)
	close(release1)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 || !strings.Contains(received[0], `"v":1`) || !strings.Contains(received[1], `"v":2`) {
		t.Fatalf("saves arrived out of order: %v", received)
	}
}

func TestBoardWindowPinAndLookupConcurrentRace(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		<-r.Context().Done()
	})
	app, driver, _ := newTestAppWithFakeDaemon(t, mux)
	if err := app.OpenBoardWindow("default", "global:ops", BoardWindowPrefs{}); err != nil {
		t.Fatal(err)
	}
	winID := driver.opened[0]

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func(k int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				app.boardWindows.setAlwaysOnTop(winID, (j+k)%2 == 0)
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_, _ = app.boardWindows.lookup(winID)
				_ = app.boardWindows.acceptRPC(app, winID, `{"id":1,"method":"Home","args":[]}`)
			}
		}()
	}
	wg.Wait()
}
