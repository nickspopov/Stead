package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestVoiceTranscriptRoutes(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "voice-1", "")
	hello := []localapi.VoiceFrame{{Speaker: "owner", StartMS: 0, EndMS: 800, Text: "hello"}, {Speaker: "delegation", StartMS: 900, EndMS: 900, RequestID: "desktop-1"}}
	hi := []localapi.VoiceFrame{{Speaker: "assistant", StartMS: 700, EndMS: 1500, Text: "*hi*"}}
	for _, batch := range []struct {
		seq    int
		frames []localapi.VoiceFrame
		want   bool
	}{{0, hello, true}, {0, hello, false}, {1, hi, true}} {
		if ok, err := d.client.AppendVoice(ctx, conv, "rtc_1", batch.seq, batch.frames, 0); ok != batch.want || err != nil {
			t.Fatalf("append %d: %v %v", batch.seq, ok, err)
		}
	}
	for name, code := range map[string]string{
		"conflict": apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "rtc_1", 1, hello, 0); return err }()),
		"gap":      apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "rtc_1", 3, hi, 0); return err }()),
		"call id":  apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "a/b", 0, hi, 0); return err }()),
		"delegation": apiCode(func() error {
			_, err := d.client.AppendVoice(ctx, conv, "rtc_2", 0, []localapi.VoiceFrame{{Speaker: "delegation", Text: "x"}}, 0)
			return err
		}()),
		"missing": apiCode(func() error { _, err := d.client.AppendVoice(ctx, "missing", "rtc_1", 0, hi, 0); return err }()),
	} {
		want := map[string]string{"conflict": localapi.CodeConflict, "gap": localapi.CodeConflict, "call id": localapi.CodeInvalidRequest, "delegation": localapi.CodeInvalidRequest, "missing": localapi.CodeNotFound}[name]
		if code != want {
			t.Fatalf("%s: %q, want %q", name, code, want)
		}
	}
	page, err := d.client.VoiceHistory(ctx, conv, 0)
	if err != nil || len(page.Calls) != 1 || page.Next != 0 || page.Calls[0].ID != "rtc_1" || page.Calls[0].Text != "" || !reflect.DeepEqual(page.Calls[0].Frames, append(hello, hi...)) {
		t.Fatalf("history %+v %v", page, err)
	}
	if started, err := time.Parse(time.RFC3339Nano, page.Calls[0].StartedAt); err != nil || time.Since(started) > time.Minute {
		t.Fatalf("started_at %q %v", page.Calls[0].StartedAt, err)
	}
	// The transcript stays out of the conversation history the model sees.
	history, err := d.client.History(ctx, conv, 0, 20)
	if err != nil || len(history.Rows) != 0 {
		t.Fatalf("conversation history %+v %v", history.Rows, err)
	}

	child, err := d.host.Tasks.Spawn(ctx, conv, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.client.AppendVoice(ctx, child.ID, "rtc_2", 0, hi, 0); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("child append: %v", err)
	}
	if _, err = d.client.VoiceHistory(ctx, child.ID, 0); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("child history: %v", err)
	}

	// The gateway authenticates its caller before this handler runs.
	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/profiles/default/conversations/" + conv + "/voice"
	for _, step := range []struct{ method, body, want string }{
		{"POST", `{"call_id":"rtc_3","seq":0,"frames":[{"speaker":"owner","start_ms":0,"end_ms":10,"text":"web"}]}`, `{"appended":true}`},
		{"POST", `{"call_id":"rtc_3","seq":1,"frames":[{"speaker":"owner","start_ms":0.5,"end_ms":10,"text":"x"}]}`, ""},
		{"POST", `{"call_id":"rtc_3","seq":1,"text":"x"}`, ""},
		{"GET", "", `{"id":"rtc_3","frames":[{"speaker":"owner","start_ms":0,"end_ms":10,"text":"web"}]}`},
	} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest(step.method, path, strings.NewReader(step.body)))
		switch {
		case step.want == "" && w.Code != http.StatusBadRequest:
			t.Fatalf("gateway %s %s: %d %s", step.method, step.body, w.Code, w.Body)
		case step.method == "POST" && step.want != "" && strings.TrimSpace(w.Body.String()) != step.want:
			t.Fatalf("gateway append: %d %s", w.Code, w.Body)
		case step.method == "GET":
			var got localapi.VoicePage
			if err = json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Calls) != 2 {
				t.Fatalf("gateway history: %d %s %v", w.Code, w.Body, err)
			}
			got.Calls[0].StartedAt = ""
			call, _ := json.Marshal(got.Calls[0])
			if strings.Replace(string(call), `"started_at":"",`, "", 1) != step.want {
				t.Fatalf("gateway call %s", call)
			}
		}
	}
}
