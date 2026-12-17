package localclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestResidentOwnerCallsUseTheContractRoutes(t *testing.T) {
	socket := filepath.Join(shortDir(t), "d.sock")
	var got []string
	echo := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		w.Write([]byte("{}"))
	}
	mux := http.NewServeMux()
	for _, route := range []string{"POST /resident/mode", "GET /resident/settings", "POST /resident/settings", "POST /resident/heartbeat", "GET /resident/inspection", "POST /commands"} {
		method, path, _ := strings.Cut(route, " ")
		mux.HandleFunc(method+" /v1/profiles/p1"+path, echo)
	}
	listen(t, socket, 0600, mux)
	client, err := NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	c, ctx := client.Profile("p1"), context.Background()
	decode := func(raw string, v any) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), v); err != nil {
			t.Fatal(err)
		}
	}
	settings, _ := json.Marshal(localapi.ResidentSettings{AutoReply: true, MergeFanIn: 4})
	var mode localapi.ResidentModeRequest
	decode(`{"id":"r1","epoch":2,"mode":"off","confirm":true}`, &mode)
	var save localapi.ResidentSettingsRequest
	decode(`{"revision":"abc","preview":true,"settings":`+string(settings)+`}`, &save)
	var beat localapi.ResidentHeartbeatRequest
	decode(`{"id":"r1","epoch":2,"request_id":"q2","name":"beat","prompt":"check in","interval_seconds":3600,"confirm":true}`, &beat)
	var create localapi.ResidentCreatePayload
	decode(`{"name":"Resident","provider":"anthropic","model":"m","confirm_on":true,"settings":`+string(settings)+`}`, &create)
	steps := []error{
		second(c.ResidentMode(ctx, mode)),
		second(c.ResidentSettings(ctx)),
		second(c.ResidentDefaults(ctx, "openai-codex", "gpt 6")),
		second(c.ResidentSave(ctx, save)),
		second(c.ResidentHeartbeat(ctx, beat)),
		second(c.ResidentInspection(ctx, 0, 0)),
		second(c.ResidentInspection(ctx, 7, 0)),
		second(c.ResidentInspection(ctx, 0, 9)),
		second(c.ResidentCreate(ctx, "q1", create)),
	}
	for i, err := range steps {
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	marshal := func(v any) string {
		data, _ := json.Marshal(v)
		return string(data)
	}
	createCommand := marshal(localapi.Command{RequestID: "q1", Type: localapi.CommandResidentCreate, Payload: json.RawMessage(marshal(create))})
	want := []string{
		"POST /v1/profiles/p1/resident/mode " + marshal(mode),
		"GET /v1/profiles/p1/resident/settings ",
		"GET /v1/profiles/p1/resident/settings?model=gpt+6&provider=openai-codex ",
		"POST /v1/profiles/p1/resident/settings " + marshal(save),
		"POST /v1/profiles/p1/resident/heartbeat " + marshal(beat),
		"GET /v1/profiles/p1/resident/inspection ",
		"GET /v1/profiles/p1/resident/inspection?runs_before=7 ",
		"GET /v1/profiles/p1/resident/inspection?folds_before=9 ",
		"POST /v1/profiles/p1/commands " + createCommand,
	}
	if len(got) != len(want) {
		t.Fatalf("requests:\n%q\nwant\n%q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("request %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func second[T any](_ T, err error) error { return err }
