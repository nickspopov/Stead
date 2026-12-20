package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const testLiveKey = "sk-test-not-a-real-key"

// fakeLive points the package at a fake OpenAI endpoint and key; it returns
// the request bodies the endpoint received.
func fakeLive(t *testing.T, key func(context.Context, string) (string, error), handler http.HandlerFunc) *[]map[string]any {
	t.Helper()
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		body["authorization"] = r.Header.Get("Authorization")
		requests = append(requests, body)
		handler(w, r)
	}))
	savedKey, savedEndpoint := liveKey, liveEndpoint
	liveKey, liveEndpoint = key, server.URL+"/v1/live/sessions"
	t.Cleanup(func() {
		liveKey, liveEndpoint = savedKey, savedEndpoint
		server.Close()
	})
	return &requests
}

func liveKeyFor(_ context.Context, root string) (string, error) {
	if root != "/root" {
		return "", errors.New("wrong root " + root)
	}
	return testLiveKey, nil
}

func liveAnswer(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{"session":{"id":"live_123"},"transport":{"type":"webrtc","sdp":"v=0 answer"}}`))
}

func TestSessionAndPreviewRequests(t *testing.T) {
	requests := fakeLive(t, liveKeyFor, liveAnswer)
	if got, err := Session(context.Background(), "/root", "cedar", "be brief", nil, "v=0 offer"); err != nil || got != "v=0 answer" {
		t.Fatalf("session: %q %v", got, err)
	}
	if got, err := Preview(context.Background(), "/root", "juni", "v=0 preview"); err != nil || got != "v=0 answer" {
		t.Fatalf("preview: %q %v", got, err)
	}
	data, _ := json.Marshal(*requests)
	want := `[{"authorization":"Bearer ` + testLiveKey + `","session":{"audio":{"output":{"voice":"cedar"}},"client":{"data_channel":{"allowed_client_events":["session.close","session.commentary.append","session.thinking.append"]}},"delegation":{"type":"client"},"instructions":"be brief","model":"gpt-live-1.2"},"transport":{"sdp":"v=0 offer","type":"webrtc"}},` +
		`{"authorization":"Bearer ` + testLiveKey + `","session":{"audio":{"output":{"voice":"juni"}},` +
		`"client":{"data_channel":{"allowed_client_events":["session.close"],"allowed_server_events":[{"type":"session.started"},{"type":"session.closed"},{"type":"error"}]}},` +
		`"input":[{"content":[{"text":"` + previewGreeting + `","type":"input_text"}],"role":"developer","type":"message"}],` +
		`"instructions":"` + previewInstructions + `","model":"gpt-live-1.2"},"transport":{"sdp":"v=0 preview","type":"webrtc"}}]`
	if string(data) != want {
		t.Fatalf("requests\n got %s\nwant %s", data, want)
	}
}

func TestSessionInputTurns(t *testing.T) {
	requests := fakeLive(t, liveKeyFor, liveAnswer)
	input := []Turn{{Role: "user", Text: "hi"}, {Role: "assistant", Text: "hello"}}
	if _, err := Session(context.Background(), "/root", "cedar", "be brief", input, "v=0 offer"); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal((*requests)[0]["session"].(map[string]any)["input"])
	want := `[{"content":[{"text":"hi","type":"input_text"}],"role":"user","type":"message"},{"content":[{"text":"hello","type":"output_text"}],"role":"assistant","type":"message"}]`
	if string(data) != want {
		t.Fatalf("input\n got %s\nwant %s", data, want)
	}
}

func TestLiveFailuresAreSafe(t *testing.T) {
	elsewhere := &atomic.Int32{}
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	for name, c := range map[string]struct {
		handler   http.HandlerFunc
		retryable bool
	}{
		"refused": {func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"bad key `+testLiveKey+` instructions"}`, http.StatusUnauthorized)
		}, false},
		"overloaded": {func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "busy", http.StatusServiceUnavailable) }, true},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}, false},
		"no sdp": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated); w.Write([]byte(`{}`)) }, false},
	} {
		fakeLive(t, liveKeyFor, c.handler)
		_, err := Session(context.Background(), "/root", "marin", "instructions", nil, "v=0")
		var live *LiveError
		if !errors.As(err, &live) || live.Retryable != c.retryable || (name == "refused") != (live.Status == http.StatusUnauthorized) ||
			strings.Contains(err.Error(), testLiveKey) || strings.Contains(err.Error(), "instructions") {
			t.Errorf("%s: %#v", name, err)
		}
	}
	if elsewhere.Load() != 0 {
		t.Fatal("followed a redirect")
	}

	requests := fakeLive(t, func(context.Context, string) (string, error) { return "", errNoKey }, liveAnswer)
	var live *LiveError
	if _, err := Preview(context.Background(), "/root", "marin", "v=0"); !errors.As(err, &live) || !strings.Contains(live.Message, "not configured") || len(*requests) != 0 {
		t.Fatalf("missing key: %v, requests %d", err, len(*requests))
	}
	fakeLive(t, func(context.Context, string) (string, error) {
		return "", errors.New("security: /private/path " + testLiveKey)
	}, liveAnswer)
	if _, err := Preview(context.Background(), "/root", "marin", "v=0"); !errors.As(err, &live) || strings.Contains(err.Error(), "path") {
		t.Fatalf("unreadable key: %v", err)
	}

	liveEndpoint = "http://127.0.0.1:1/v1/live/sessions"
	liveKey = liveKeyFor
	if _, err := Preview(context.Background(), "/root", "marin", "v=0"); !errors.As(err, &live) || !live.Retryable || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("unreachable: %v", err)
	}
}
