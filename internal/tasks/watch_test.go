package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestWatchFileLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watched")
	spec := WatchSpec{Kind: "file", Target: path}
	observe := func(content []byte, exists bool) string {
		t.Helper()
		got, err := observeWatch(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		want := watchFileState{Exists: exists}
		if exists {
			sum := sha256.Sum256(content)
			want.SHA256 = hex.EncodeToString(sum[:])
			want.Size = int64(len(content))
		}
		encoded, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(encoded) {
			t.Fatalf("state = %s; want %s", got, encoded)
		}
		again, err := observeWatch(context.Background(), spec)
		if err != nil || again != got {
			t.Fatalf("unchanged state = %q, %v; want %q", again, err, got)
		}
		return got
	}
	missing := observe(nil, false)
	firstContent := []byte("first")
	if err := os.WriteFile(path, firstContent, 0600); err != nil {
		t.Fatal(err)
	}
	first := observe(firstContent, true)
	// Equal-size edits must change the state even without a size change.
	changedContent := []byte("other")
	if err := os.WriteFile(path, changedContent, 0600); err != nil {
		t.Fatal(err)
	}
	changed := observe(changedContent, true)
	if first == changed {
		t.Fatal("content change did not change observed state")
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	observe(nil, true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if deleted := observe(nil, false); deleted != missing {
		t.Fatalf("deleted state = %q; want original missing state %q", deleted, missing)
	}
}

func TestValidateWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	for _, spec := range []WatchSpec{
		{Kind: "command", Target: path},
		{Kind: "exec", Target: "relative"},
		{Kind: "file", Target: path, NotifyInitial: true},
		{Kind: "", Target: path},
		{Kind: "file", Target: "relative"},
		{Kind: "file", Target: ""},
	} {
		if err := validateWatch(spec); err == nil {
			t.Errorf("validateWatch(%+v) succeeded", spec)
		}
		if _, err := observeWatch(context.Background(), spec); err == nil {
			t.Errorf("observeWatch(%+v) succeeded", spec)
		}
	}
	if err := validateWatch(WatchSpec{Kind: "file", Target: path}); err != nil {
		t.Fatalf("missing absolute target is valid: %v", err)
	}
}

func TestWatchRejectsNonregularAndOversize(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "regular")
	if err := os.WriteFile(file, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxWatchFileSize + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{dir, link, fifo, large} {
		if _, err := observeWatch(context.Background(), WatchSpec{Kind: "file", Target: target}); err == nil {
			t.Errorf("accepted invalid target %q", target)
		}
	}
	if err := os.Truncate(large, maxWatchFileSize); err != nil {
		t.Fatal(err)
	}
	if _, err := observeWatch(context.Background(), WatchSpec{Kind: "file", Target: large}); err != nil {
		t.Fatalf("file at size limit rejected: %v", err)
	}
}

func TestWatchCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state, err := observeWatch(ctx, WatchSpec{Kind: "file", Target: filepath.Join(t.TempDir(), "missing")})
	if !errors.Is(err, context.Canceled) || state != "" {
		t.Fatalf("cancelled observation = %q, %v", state, err)
	}
}

// Cancelling from Err makes cancellation during a multi-chunk read deterministic.
type watchReadCancelContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *watchReadCancelContext) Err() error {
	ctx.checks++
	if ctx.checks == 4 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestWatchCancellationWhileReading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, make([]byte, 256<<10), 0600); err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &watchReadCancelContext{Context: base, cancel: cancel}
	state, err := observeWatch(ctx, WatchSpec{Kind: "file", Target: path})
	if !errors.Is(err, context.Canceled) || state != "" {
		t.Fatalf("cancelled read = %q, %v", state, err)
	}
}

func TestWatchHTTPState(t *testing.T) {
	var mu sync.Mutex
	status, body := http.StatusOK, "private first body"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s; want GET", r.Method)
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("X-Private", "secret-header")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	spec := WatchSpec{Kind: "http", Target: server.URL}
	observe := func(wantStatus int, wantBody string) string {
		t.Helper()
		got, err := observeWatch(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(wantBody))
		want, err := json.Marshal(watchHTTPState{StatusCode: wantStatus, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(wantBody))})
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("state = %s; want %s", got, want)
		}
		if strings.Contains(got, wantBody) || strings.Contains(got, "secret-header") || strings.Contains(got, "X-Private") {
			t.Fatalf("raw response leaked in state: %s", got)
		}
		return got
	}
	first := observe(http.StatusOK, body)
	if again := observe(http.StatusOK, body); again != first {
		t.Fatal("unchanged response changed state")
	}
	mu.Lock()
	body = "private other body"
	mu.Unlock()
	changed := observe(http.StatusOK, "private other body")
	if changed == first {
		t.Fatal("body change did not change state")
	}
	for _, code := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		mu.Lock()
		status = code
		mu.Unlock()
		if got := observe(code, "private other body"); got == changed {
			t.Fatal("status change did not change state")
		}
	}
}

func TestValidateHTTPWatch(t *testing.T) {
	for _, target := range []string{
		"", "relative", "//example.com/path", "file:///tmp/file", "ftp://example.com", "http:///path", "http://:80", "http://user:password@example.com", "https://user@example.com", "http://%invalid",
	} {
		spec := WatchSpec{Kind: "http", Target: target}
		if err := validateWatch(spec); err == nil {
			t.Errorf("accepted invalid HTTP target %q", target)
		}
		if _, err := observeWatch(context.Background(), spec); err == nil {
			t.Errorf("observed invalid HTTP target %q", target)
		}
	}
	for _, target := range []string{"http://example.com/path?q=yes", "https://example.com", "http://127.0.0.1:1234", "http://[::1]:1234"} {
		if err := validateWatch(WatchSpec{Kind: "http", Target: target}); err != nil {
			t.Errorf("rejected valid HTTP target %q: %v", target, err)
		}
	}
}

func TestWatchHTTPBodyLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flush first to omit Content-Length and exercise the streaming cap.
		w.(http.Flusher).Flush()
		size := maxWatchHTTPSize
		if r.URL.Path == "/oversize" {
			size++
		}
		_, _ = w.Write(make([]byte, size))
	}))
	defer server.Close()
	if _, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: server.URL + "/oversize"}); err == nil {
		t.Fatal("oversize HTTP body accepted")
	}
	if _, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: server.URL}); err != nil {
		t.Fatalf("body at limit rejected: %v", err)
	}
}

func TestWatchHTTPCancelledContext(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	state, err := observeWatch(ctx, WatchSpec{Kind: "http", Target: server.URL})
	if !errors.Is(err, context.Canceled) || state != "" {
		t.Fatalf("cancelled HTTP read = %q, %v", state, err)
	}
	state, err = observeWatch(ctx, WatchSpec{Kind: "http", Target: server.URL})
	if !errors.Is(err, context.Canceled) || state != "" {
		t.Fatalf("pre-cancelled HTTP watch = %q, %v", state, err)
	}
}

func TestWatchHTTPRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/final":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("final response"))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	redirected, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: server.URL + "/redirect"})
	if err != nil {
		t.Fatal(err)
	}
	final, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: server.URL + "/final"})
	if err != nil || redirected != final {
		t.Fatalf("redirected state = %q; final = %q, %v", redirected, final, err)
	}
	if _, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: server.URL + "/loop"}); err == nil {
		t.Fatal("redirect loop accepted")
	}
}

func TestWatchHTTPTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	target := server.URL
	server.Close()
	if state, err := observeWatch(context.Background(), WatchSpec{Kind: "http", Target: target}); err == nil || state != "" {
		t.Fatalf("transport failure = %q, %v", state, err)
	}
}
