package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/profiles"
)

// fakeHost is a HostConfig backed by maps; set changes it and wakes streams.
type fakeHost struct {
	mu       sync.Mutex
	profiles []localapi.Profile
	sources  []EventSource
	changed  chan struct{}
	calls    []string
	err      error
}

func (f *fakeHost) config() HostConfig {
	return HostConfig{
		Profiles: func() []localapi.Profile {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]localapi.Profile(nil), f.profiles...)
		},
		Handler: func(id string, network bool) (http.Handler, string, bool) {
			for _, p := range f.config().Profiles() {
				if p.ID == id && p.State == "running" {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "%s %v %s", id, network, r.URL.Path) }), p.State, true
				} else if p.ID == id {
					return nil, p.State, true
				}
			}
			return nil, "", false
		},
		Primary:   func(bool) http.Handler { return nil },
		Lifecycle: f,
		Sources: func() []EventSource {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]EventSource(nil), f.sources...)
		},
		Changed: func() <-chan struct{} { f.mu.Lock(); defer f.mu.Unlock(); return f.changed },
	}
}

func (f *fakeHost) set(profiles []localapi.Profile, sources []EventSource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profiles, f.sources = profiles, sources
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeHost) record(call string) (localapi.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return localapi.Profile{ID: "kira", Name: "Kira", State: "starting"}, f.err
}

func (f *fakeHost) Create(_ context.Context, r localapi.ProfileCreateRequest) (localapi.Profile, error) {
	return f.record(fmt.Sprintf("create %s %s %v %v", r.Name, r.Role, r.Copy, r.Copy == nil))
}
func (f *fakeHost) Rename(id, name string) (localapi.Profile, error) {
	return f.record("rename " + id + " " + name)
}
func (f *fakeHost) Archive(id string) (string, error) {
	_, err := f.record("archive " + id)
	return id + "-20261129T000000Z", err
}
func (f *fakeHost) Start(id string) (localapi.Profile, bool, error) {
	p, err := f.record("start " + id)
	return p, id != "default", err
}
func (f *fakeHost) Stop(id string) (localapi.Profile, error)    { return f.record("stop " + id) }
func (f *fakeHost) Restart(id string) (localapi.Profile, error) { return f.record("restart " + id) }

func hostRequest(t *testing.T, server *httptest.Server, method, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var b strings.Builder
	bufio.NewReader(res.Body).WriteTo(&b)
	return res.StatusCode, strings.TrimSpace(b.String())
}

func TestHostHandlerProfilesAndLifecycle(t *testing.T) {
	f := &fakeHost{changed: make(chan struct{}), profiles: []localapi.Profile{{ID: "default", Name: "Stead", State: "running"}, {ID: "kira", Name: "Kira", State: "stopped"}}}
	server := httptest.NewServer(NewHostGatewayHandler(f.config()))
	defer server.Close()
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/v1/profiles/kira", "", 200, `{"id":"kira","name":"Kira","state":"stopped"}`},
		{"GET", "/v1/profiles/ghost", "", 404, `"code":"not_found"`},
		{"GET", "/v1/profiles/default/conversations", "", 200, "default true /v1/profiles/default/conversations"},
		{"GET", "/v1/profiles/kira/conversations", "", 409, `"code":"profile_unavailable"`},
		{"POST", "/v1/profiles", `{"name":"Kira","role":"research"}`, 201, `"state":"starting"`},
		{"POST", "/v1/profiles", `{"name":"Kira","copy":[]}`, 201, `"id":"kira"`},
		{"POST", "/v1/profiles", `{"name":"Kira","bogus":1}`, 400, `"code":"invalid_request"`},
		{"PATCH", "/v1/profiles/kira", `{"name":"Kira Two"}`, 200, `"id":"kira"`},
		{"DELETE", "/v1/profiles/kira", "", 200, `{"id":"kira","archive":"kira-20261129T000000Z"}`},
		{"POST", "/v1/profiles/kira/start", "", 202, `"id":"kira"`},
		{"POST", "/v1/profiles/default/start", "", 200, `"id":"kira"`},
		{"POST", "/v1/profiles/kira/stop", "", 200, `"id":"kira"`},
		{"POST", "/v1/profiles/kira/restart", "", 202, `"id":"kira"`},
		{"PUT", "/v1/profiles/kira", "", 404, `"code":"not_found"`},
	} {
		code, body := hostRequest(t, server, c.method, c.path, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Fatalf("%s %s = %d %s, want %d %s", c.method, c.path, code, body, c.code, c.want)
		}
	}
	want := "create Kira research [] true|create Kira  [] false|rename kira Kira Two|archive kira|start kira|start default|stop kira|restart kira"
	if got := strings.Join(f.calls, "|"); got != want {
		t.Fatalf("calls %s\nwant  %s", got, want)
	}
	for err, want := range map[error]string{
		fmt.Errorf("%w: bad", profiles.ErrInvalid): "400 invalid_request", fmt.Errorf("%w: x", profiles.ErrNotFound): "404 not_found",
		profiles.ErrDefault: "409 conflict", profiles.ErrRunning: "409 conflict", profiles.ErrExists: "409 conflict", errors.New("disk /secret/path"): "500 internal",
	} {
		f.err = err
		code, body := hostRequest(t, server, "DELETE", "/v1/profiles/kira", "")
		var apiErr localapi.Error
		json.Unmarshal([]byte(body), &apiErr)
		if got := fmt.Sprintf("%d %s", code, apiErr.Code); got != want || strings.Contains(body, "/secret") {
			t.Fatalf("%v: %s %s", err, got, body)
		}
	}
}

// sse reads frames of one event stream; the channel closes with the stream.
func sse(t *testing.T, server *httptest.Server, query string) (<-chan localapi.Event, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/v1/events"+query, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("events: %v %v", res, err)
	}
	events := make(chan localapi.Event, 64)
	go func() {
		defer close(events)
		defer res.Body.Close()
		scanner := bufio.NewScanner(res.Body)
		var id string
		for scanner.Scan() {
			line := scanner.Text()
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				id = v
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var event localapi.Event
				if err := json.Unmarshal([]byte(data), &event); err != nil || (id != "" && id != event.Cursor) {
					panic(fmt.Sprintf("frame %q id %q: %v", data, id, err))
				}
				id = ""
				events <- event
			}
		}
	}()
	return events, cancel
}

func next(t *testing.T, events <-chan localapi.Event) localapi.Event {
	t.Helper()
	select {
	case e, ok := <-events:
		if !ok {
			t.Fatal("stream closed")
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return localapi.Event{}
}

func describe(e localapi.Event) string {
	s := e.ProfileID + " " + e.Kind
	switch e.Kind {
	case localapi.EventResync:
		var p localapi.ResyncPayload
		json.Unmarshal(e.Payload, &p)
		s += " " + p.Reason
	case localapi.EventProfileChanged:
		var p localapi.Profile
		json.Unmarshal(e.Payload, &p)
		s += " " + p.State
	default:
		s += " " + e.ConversationID
	}
	return s
}

func TestHostEventsMergeProfilesWithCompositeCursor(t *testing.T) {
	a, b := engine.NewHub(), engine.NewHub()
	f := &fakeHost{changed: make(chan struct{})}
	running := []localapi.Profile{{ID: "default", State: "running"}, {ID: "kira", State: "running"}}
	f.set(running, []EventSource{{ProfileID: "default", Instance: "i1", Hub: a}, {ProfileID: "kira", Instance: "k1", Hub: b}})
	server := httptest.NewServer(NewHostGatewayHandler(f.config()))
	defer server.Close()

	events, stop := sse(t, server, "")
	time.Sleep(50 * time.Millisecond) // subscribed once ": connected" is written; the replay window covers a race
	a.Observe(engine.Event{Kind: engine.EventRunStarted, ConversationID: "c-default"})
	first := next(t, events)
	b.Observe(engine.Event{Kind: engine.EventRunStarted, ConversationID: "c-kira"})
	second := next(t, events)
	if describe(first) != "default run.started c-default" || describe(second) != "kira run.started c-kira" {
		t.Fatalf("merged: %s / %s", describe(first), describe(second))
	}
	positions, ok := decodeHostCursor(second.Cursor)
	if !ok || positions["default"] != "i1:1" || positions["kira"] != "k1:1" {
		t.Fatalf("cursor %q = %v", second.Cursor, positions)
	}

	// kira restarts (a new instance and hub), nova is created, default stops.
	c := engine.NewHub()
	f.set([]localapi.Profile{{ID: "default", State: "stopped"}, {ID: "kira", State: "running", Name: "K"}, {ID: "nova", State: "starting"}},
		[]EventSource{{ProfileID: "kira", Instance: "k2", Hub: c}})
	got := map[string]bool{}
	for range 4 {
		got[describe(next(t, events))] = true
	}
	for _, want := range []string{"default profile.changed stopped", "kira profile.changed running", "nova profile.changed starting", "kira resync restart"} {
		if !got[want] {
			t.Fatalf("after changes %v, missing %q", got, want)
		}
	}
	b.Observe(engine.Event{Kind: engine.EventRunFinished, ConversationID: "old-kira"})
	c.Observe(engine.Event{Kind: engine.EventRunFinished, ConversationID: "new-kira"})
	if e := next(t, events); describe(e) != "kira run.finished new-kira" {
		t.Fatalf("after restart: %s", describe(e))
	}
	f.set([]localapi.Profile{{ID: "default", State: "stopped"}, {ID: "kira", State: "running", Name: "K"}}, []EventSource{{ProfileID: "kira", Instance: "k2", Hub: c}})
	archived := next(t, events)
	if describe(archived) != "nova profile.changed archived" {
		t.Fatalf("archive: %s", describe(archived))
	}
	cursor := archived.Cursor
	stop()

	// Resume: kira replays from its position; default (not running) and a
	// profile missing from the cursor need a resync of that profile only.
	f.set(running[:0], nil)
	f.set([]localapi.Profile{{ID: "kira", State: "running"}, {ID: "solo", State: "running"}}, []EventSource{{ProfileID: "kira", Instance: "k2", Hub: c}, {ProfileID: "solo", Instance: "s1", Hub: a}})
	c.Observe(engine.Event{Kind: engine.EventMessageAppended, ConversationID: "missed"})
	events, stop = sse(t, server, "?after="+cursor)
	got = map[string]bool{}
	for range 2 {
		got[describe(next(t, events))] = true
	}
	if !got["solo resync restart"] || !got["kira message.appended missed"] {
		t.Fatalf("resume: %v", got)
	}
	stop()

	events, stop = sse(t, server, "?after=abc:12")
	defer stop()
	if e := next(t, events); describe(e) != " resync restart" {
		t.Fatalf("old cursor: %s", describe(e))
	}
	if _, open := <-events; open {
		t.Fatal("stream stays open after a stream resync")
	}
	if code, body := hostRequest(t, server, "GET", "/v1/events?after=zzz", ""); code != 400 {
		t.Fatalf("malformed cursor: %d %s", code, body)
	}
	events, stop2 := sse(t, server, "?profile=solo")
	defer stop2()
	time.Sleep(50 * time.Millisecond)
	c.Observe(engine.Event{Kind: engine.EventRunStarted, ConversationID: "filtered"})
	a.Observe(engine.Event{Kind: engine.EventRunStarted, ConversationID: "solo-run"})
	if e := next(t, events); describe(e) != "solo run.started solo-run" {
		t.Fatalf("profile filter: %s", describe(e))
	}
}
