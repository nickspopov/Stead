package boardsource

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func testPython(t *testing.T) string {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("STEAD_TEST_PYTHON is not set")
	}
	return python
}

func openStore(t *testing.T, dir string) *store.Store {
	db, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func settle(t *testing.T, m *Manager, key string, s Spec) Snapshot {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, err := m.Get(context.Background(), key, s, false)
		if err != nil {
			t.Fatal(err)
		}
		if !snapshot.Running {
			return snapshot
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("source did not finish")
	return Snapshot{}
}

func TestValidate(t *testing.T) {
	for _, s := range []Spec{{}, {Command: []string{"true"}, Python: "1"}, {Command: []string{""}},
		{Python: "1", Dir: "relative"}, {Python: "1", Refresh: -1}, {Python: "1", Timeout: MaxTimeout + 1}} {
		if s.Validate() == nil {
			t.Errorf("%+v validated", s)
		}
	}
}

func TestDedupPersistAndGeneration(t *testing.T) {
	python := testPython(t)
	dir := t.TempDir()
	db := openStore(t, dir)
	counter := filepath.Join(dir, "runs")
	code := "import os,time\nopen(" + quote(counter) + ",'a').write('x')\ntime.sleep(0.3)\nprint('{\"home\": \"%s\"}' % os.environ['STEAD_HOME'])"
	s := Spec{Python: code, Generation: "1"}

	m := New(db, python)
	m.Env = []string{"STEAD_HOME=/agent"}
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.Get(context.Background(), "global:a", s, true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got := settle(t, m, "global:a", s)
	if string(got.Data) != `{"home":"/agent"}` || got.Error != "" || got.UpdatedAt == "" {
		t.Fatalf("snapshot = %+v", got)
	}
	if runs, _ := os.ReadFile(counter); string(runs) != "x" {
		t.Fatalf("runs = %q", runs)
	}
	m.Close()

	raw, err := db.GetState(context.Background(), statePrefix+"global:a")
	if err != nil || strings.Contains(string(raw), "STEAD_HOME") {
		t.Fatalf("cached state = %s, %v", raw, err)
	}

	m = New(db, python)
	defer m.Close()
	cached, err := m.Get(context.Background(), "global:a", s, false)
	if err != nil || cached.Running || string(cached.Data) != string(got.Data) {
		t.Fatalf("restored = %+v, %v", cached, err)
	}
	s.Generation = "2"
	if fresh, _ := m.Get(context.Background(), "global:a", s, false); fresh.Data != nil || !fresh.Running {
		t.Fatalf("new generation = %+v", fresh)
	}
	settle(t, m, "global:a", s)
	if runs, _ := os.ReadFile(counter); string(runs) != "xx" {
		t.Fatalf("runs = %q", runs)
	}
}

func TestFailureKeepsLastGoodData(t *testing.T) {
	python := testPython(t)
	dir := t.TempDir()
	m := New(openStore(t, dir), python)
	defer m.Close()
	flag := filepath.Join(dir, "fail")
	s := Spec{Python: "import os,sys\nif os.path.exists(" + quote(flag) + "):\n    sys.stderr.write('secret')\n    sys.exit(3)\nprint(1)"}
	settle(t, m, "c1", s)
	os.WriteFile(flag, nil, 0o600)
	m.Get(context.Background(), "c1", s, true)
	got := settle(t, m, "c1", s)
	if string(got.Data) != "1" || !strings.Contains(got.Error, "exit status 3") || strings.Contains(got.Error, "secret") {
		t.Fatalf("snapshot = %+v", got)
	}
}

func TestLimits(t *testing.T) {
	python := testPython(t)
	m := New(openStore(t, t.TempDir()), python)
	defer m.Close()
	for _, c := range []struct {
		spec Spec
		want string
	}{
		{Spec{Python: "print('x' * 300000)"}, "exceeds"},
		{Spec{Python: "print('not json')"}, "not valid JSON"},
		{Spec{Command: []string{"/bin/sh", "-c", "sleep 30 & sleep 30"}, Timeout: 1}, "timed out"},
	} {
		start := time.Now()
		got := settle(t, m, c.want, c.spec)
		if !strings.Contains(got.Error, c.want) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: snapshot = %+v after %s", c.want, got, time.Since(start))
		}
	}
}

func TestCloseCancelsRun(t *testing.T) {
	m := New(openStore(t, t.TempDir()), "")
	s := Spec{Command: []string{"/bin/sleep", "30"}}
	if got, err := m.Get(context.Background(), "k", s, false); err != nil || !got.Running {
		t.Fatalf("snapshot = %+v, %v", got, err)
	}
	start := time.Now()
	m.Close()
	if time.Since(start) > 5*time.Second {
		t.Fatal("close did not cancel the run")
	}
	if _, err := m.Get(context.Background(), "k", s, false); err == nil {
		t.Fatal("get after close succeeded")
	}
}

func quote(path string) string { return "r'" + path + "'" }
