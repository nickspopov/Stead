package phonegateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func sessionRig(t *testing.T) (*rig, testPhone, string) {
	t.Helper()
	r, p := pairedRig(t)
	return r, p, r.unlock(p)
}

func (r *rig) request(method, path, token, body string) *http.Response {
	r.t.Helper()
	request, err := http.NewRequest(method, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Cookie", "secret=1")
	request.Header.Set("Origin", "https://example.com")
	response, err := r.client.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { response.Body.Close() })
	return response
}

// want requires the status and, unless "", the details.reason or else the code.
func (r *rig) want(method, path, token, body string, status int, reason string) {
	r.t.Helper()
	response := r.request(method, path, token, body)
	raw, _ := io.ReadAll(response.Body)
	var e localapi.Error
	json.Unmarshal(raw, &e)
	got := e.Details["reason"]
	if got == "" {
		got = e.Code
	}
	if response.StatusCode != status || reason != "" && got != reason {
		r.t.Fatalf("%s %s = %d %s, want %d %s", method, path, response.StatusCode, raw, status, reason)
	}
}

func (r *rig) wantSession(token string, status int) {
	r.t.Helper()
	response := r.request("GET", "/session", token, "")
	raw, _ := io.ReadAll(response.Body)
	want := map[int]string{200: `{"status":"active"}`, 401: `{"status":"unauthorized"}`}[status]
	if response.StatusCode != status || strings.TrimSpace(string(raw)) != want {
		r.t.Fatalf("GET /session = %d %s, want %d", response.StatusCode, raw, status)
	}
}

func TestSessionLife(t *testing.T) {
	r, p, first := sessionRig(t)
	for _, bad := range []string{"", "x", encode(make([]byte, 32)), strings.TrimRight(first, "=")} {
		r.wantSession(bad, 401)
		r.want("GET", "/v1/profiles", bad, "", 401, "unauthorized")
		r.want("GET", "/v1/no/such/route", bad, "", 401, "unauthorized")
	}
	if _, _, n := r.api.take(); n != 0 {
		t.Fatalf("%d unauthorized requests reached the API", n)
	}
	r.clock.advance(sessionLife - time.Second)
	r.wantSession(first, 200)
	second := r.unlock(p)
	r.wantSession(first, 401)
	r.clock.advance(sessionLife - time.Second)
	r.wantSession(second, 200) // use does not extend it
	r.clock.advance(time.Second)
	r.wantSession(second, 401)
	r.unlock(p)
}

// Every end of a session cuts what is open: a stream does not look complete,
// and a request without an answer gets 401, so the phone reports a change as unconfirmed.
func TestEverySessionEndCutsOpenRequests(t *testing.T) {
	for name, end := range map[string]func(*rig, testPhone){
		"revoke":  func(r *rig, p testPhone) { r.service.Revoke() },
		"expiry":  func(r *rig, p testPhone) { r.clock.advance(sessionLife) },
		"replace": func(r *rig, p testPhone) { r.unlock(p) },
	} {
		t.Run(name, func(t *testing.T) {
			r, p, token := sessionRig(t)
			stream := bufio.NewReader(r.request("GET", "/v1/events", token, "").Body)
			if line, err := stream.ReadString('\n'); err != nil || line != "data: {}\n" {
				t.Fatalf("first event = %q, %v", line, err)
			}
			answers := make(chan int, 2)
			for _, path := range []string{"chat", "history"} {
				go func() {
					request, _ := http.NewRequest("GET", r.url+"/v1/profiles/p/conversations/c/"+path, nil)
					request.Header.Set("Authorization", "Bearer "+token)
					response, err := r.client.Do(request)
					if err != nil {
						answers <- -1
						return
					}
					defer response.Body.Close()
					var refused localapi.Error
					if err := json.NewDecoder(response.Body).Decode(&refused); err != nil || refused.Code != "unauthorized" || response.Header.Get("Content-Range") != "" {
						answers <- -2 // the refusal is mixed with the late answer
						return
					}
					answers <- response.StatusCode
				}()
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
				r.api.mu.Lock()
				n := len(r.api.seen)
				r.api.mu.Unlock()
				if n == 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the slow requests did not arrive")
				}
			}
			end(r, p)
			broken := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, stream); broken <- err }()
			timeout := time.After(5 * time.Second)
			for range 4 {
				select {
				case err := <-broken:
					if err == nil {
						t.Error("the stream ended as if it were complete")
					}
				case <-r.api.ended:
				case status := <-answers:
					if status != 401 {
						t.Errorf("open request = %d", status)
					}
				case <-timeout:
					t.Fatal("still open")
				}
			}
		})
	}
}

// The pairing timeouts of 10 s must not reach a stream, and headers must not wait for the first event.
func TestStreamOutlivesServerTimeouts(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 12 s")
	}
	t.Parallel()
	r, _, token := sessionRig(t)
	response := r.request("GET", "/v1/events?silent=1", token, "")
	if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d", response.StatusCode)
	}
	select {
	case <-r.api.ended:
		t.Fatal("the stream was cut off")
	case <-time.After(12 * time.Second):
	}
	response.Body.Close()
	select {
	case <-r.api.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream survives the phone")
	}
}

func TestForwardsOnlyWhatIsNeeded(t *testing.T) {
	r, _, token := sessionRig(t)
	r.want("GET", "/v1/profiles/p/boards/global%3Atrip/data?revision=3&force=true", token, "", 202, "")
	got, _, _ := r.api.take()
	if got.URL.Path != "/v1/profiles/p/boards/global:trip/data" || got.URL.RawQuery != "revision=3&force=true" || got.Host != "stead" {
		t.Fatalf("forwarded %s %s", got.Host, got.URL)
	}
	for name := range got.Header {
		if name != "Content-Type" && name != "Accept" {
			t.Errorf("header %s reached the API", name)
		}
	}
}

func TestRouteAllowlist(t *testing.T) {
	r, _, token := sessionRig(t)
	const p, c = "/v1/profiles/p", "/v1/profiles/p/conversations/c"
	for _, refused := range []string{
		"GET /v1/phone", "POST /v1/phone/pair", "POST /v1/phone/approve", "POST /v1/phone/cancel", "POST /v1/phone/revoke",
		"GET /v1/signin", "POST /v1/signin", "GET /v1/models", "GET /v1/host/resources",
		"POST /v1/info", "HEAD /v1/info", "GET /v1/", "POST /v1/profiles",
		"GET " + p, "PATCH " + p, "DELETE " + p, "POST " + p + "/start", "POST " + p + "/stop", "POST " + p + "/restart",
		"POST " + c + "/attachments/path", "POST " + c + "/attachments%2Fpath", "GET " + c + "/attachments/a/path",
		"GET " + c + "/messages/1/attachments/0/path", "GET " + c + "/kernel", "GET " + c + "/runs/r/notification-preview",
		"GET " + p + "/instructions", "POST " + p + "/instructions", "GET " + p + "/skills", "POST " + p + "/mcp/switch",
		"POST " + p + "/resident/mode", "GET " + p + "/boards/global/media", "POST " + p + "/boards/global/media",
		"POST " + p + "/resident/settings", "POST " + p + "/resident/heartbeat", "POST " + p + "/models/context",
		"POST " + p + "/voice/settings", "POST " + p + "/voice/key", "DELETE " + p + "/voice/key",
		"GET " + p + "/artifacts/..", "GET " + p + "/artifacts/%2e%2e", "GET " + p + "/artifacts/a%2Fb", "GET " + p + "/artifacts/a%00",
		"GET " + p + "/artifacts/", "GET /v1//profiles", "GET /v1/%70rofiles", "GET /v1/profiles/",
	} {
		method, path, _ := strings.Cut(refused, " ")
		reason := "route_not_allowed"
		if method == "HEAD" {
			reason = "" // no body to carry it
		}
		r.want(method, path, token, "", 403, reason)
	}
	for _, voice := range []string{"GET " + c + "/voice", "POST " + c + "/voice", "GET " + c + "/voice/preview", "POST " + c + "/voice/session", "POST " + p + "/voice/preview"} {
		method, path, _ := strings.Cut(voice, " ")
		r.want(method, path, token, "", 403, "voice_disabled")
	}
	raw, _ := io.ReadAll(r.request("GET", p+"/voice/settings", token, "").Body)
	var settings localapi.VoiceSettings
	if err := json.Unmarshal(raw, &settings); err != nil || settings.Configured {
		t.Fatalf("voice settings = %s, %v", raw, err)
	}
	r.want("GET", "/v1/profiles?a=%zz", token, "", 400, "invalid_request")
	if _, _, n := r.api.take(); n != 0 {
		t.Fatalf("%d refused requests reached the API", n)
	}
	for _, path := range []string{"/v2/info", "/v1", "/"} {
		if response := r.request("GET", path, token, ""); response.StatusCode != 400 {
			t.Errorf("%s = %d", path, response.StatusCode)
		}
	}
}

func TestBodyLimits(t *testing.T) {
	r, _, token := sessionRig(t)
	const p = "/v1/profiles/p"
	for path, limit := range map[string]int{
		p + "/conversations/c/attachments?name=a.jpg": 5 << 20,
		p + "/conversations/c/seen":                   16 << 10,
		p + "/boards/global/state":                    272 << 10,
	} {
		r.want("POST", path, token, strings.Repeat("x", limit), 202, "")
		if _, body, _ := r.api.take(); len(body) != limit {
			t.Fatalf("%s: %d bytes forwarded", path, len(body))
		}
		r.want("POST", path, token, strings.Repeat("x", limit+1), 413, "too_large")
	}
	r.want("DELETE", p+"/conversations/c/attachments/a", token, "x", 413, "too_large")
	if _, _, n := r.api.take(); n != 0 {
		t.Fatalf("%d oversized requests reached the API", n)
	}
}

func TestCommands(t *testing.T) {
	r, _, token := sessionRig(t)
	const path = "/v1/profiles/p/commands"
	command := func(kind, payload string) string {
		return `{"request_id":"r-1","type":"` + kind + `","conversation_id":"c","payload":` + payload + `}`
	}
	passes := func(path, body, want string) {
		t.Helper()
		r.want("POST", path, token, body, 202, "")
		if _, got, _ := r.api.take(); strings.TrimSpace(got) != want {
			t.Fatalf("forwarded %s, want %s", got, want)
		}
	}
	for kind := range allowedCommands {
		if kind != "conversation.create" {
			body := command(kind, `{"n":9007199254740993,"t":"<&>"}`)
			passes(path, body, body)
		}
	}
	passes(path, `{"request_id":"r","type":"conversation.create","payload":{"name":"A","cwd":""}}`, `{"request_id":"r","type":"conversation.create","payload":{"name":"A"}}`)
	// JSON keys are read without regard to case and the last one wins; so does the check.
	passes(path, `{"request_id":"r","type":"channel.deliver","Type":"input.submit","conversation_id":"c","payload":{}}`, `{"request_id":"r","type":"input.submit","conversation_id":"c","payload":{}}`)

	create := func(payload string) string {
		return `{"request_id":"r","type":"conversation.create","payload":` + payload + `}`
	}
	for body, reason := range map[string]string{
		command("model.set_default", "{}"): "command_not_allowed",
		command("model.set", "{}"):         "command_not_allowed",
		command("channel.deliver", "{}"):   "command_not_allowed",
		command("resident.create", "{}"):   "command_not_allowed",
		command("native_tools.set", "{}"):  "command_not_allowed",
		command("context.compact", "{}"):   "command_not_allowed",
		command("Input.submit", "{}"):      "command_not_allowed",
		`{"request_id":"r","type":"input.submit","TYPE":"channel.deliver","payload":{}}`: "command_not_allowed",
		create(`{"name":"A","provider":"fake","model":"echo"}`):                          "model_not_allowed",
		create(`{"name":"A","Model":"echo"}`):                                            "model_not_allowed",
		create(`{"name":"A","CWD":"/tmp"}`):                                              "local_only",
		create(`{"name":"A","native_tools":["Bash"]}`):                                   "local_only",
		create(`{"name":"A","other":1}`):                                                 "invalid_request",
		command("input.submit", "[]"):                                                    "invalid_request",
		command("input.submit", "{}") + "{}":                                             "invalid_request",
		`{"request_id":"r","type":"input.submit"}`:                                       "invalid_request",
		`{"request_id":"a b","type":"input.submit","payload":{}}`:                        "invalid_request",
		`{"request_id":"r","type":"input.submit","payload":{},"extra":1}`:                "invalid_request",
	} {
		status := 403
		if reason == "invalid_request" {
			status = 400
		}
		r.want("POST", path, token, body, status, reason)
	}
	const access, files = "/v1/profiles/p/boards/global/access", "/v1/profiles/p/boards/global/files"
	r.want("POST", access, token, `{"id":"g","action":"allow"}`, 403, "local_only")
	r.want("POST", access, token, `{"id":"g","action":"revoke","Action":"allow-media"}`, 403, "local_only")
	for _, op := range []string{"write", "create", "rename", "remove", "List", ""} {
		r.want("POST", files, token, `{"revision":1,"grant":"g","op":"`+op+`","args":{}}`, 403, "local_only")
	}
	if _, _, n := r.api.take(); n != 0 {
		t.Fatalf("%d refused commands reached the API", n)
	}
	passes(access, `{"id":"g","action":"revoke"}`, `{"id":"g","action":"revoke"}`)
	for _, op := range []string{"list", "read", "search"} {
		call := `{"revision":1,"grant":"g","op":"` + op + `","args":{"path":"a"}}`
		passes(files, call, call)
	}
}
