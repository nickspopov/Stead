package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestVoiceTranscriptRoutes(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "voice-1", "")
	for _, chunk := range []struct {
		seq  int
		text string
		want bool
	}{{0, "Owner: hello\n", true}, {0, "Owner: hello\n", false}, {1, "Agent: *hi*", true}} {
		if ok, err := d.client.AppendVoice(ctx, conv, "rtc_1", chunk.seq, chunk.text); ok != chunk.want || err != nil {
			t.Fatalf("append %d: %v %v", chunk.seq, ok, err)
		}
	}
	for name, code := range map[string]string{
		"conflict": apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "rtc_1", 1, "other"); return err }()),
		"gap":      apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "rtc_1", 3, "x"); return err }()),
		"call id":  apiCode(func() error { _, err := d.client.AppendVoice(ctx, conv, "a/b", 0, "x"); return err }()),
		"missing":  apiCode(func() error { _, err := d.client.AppendVoice(ctx, "missing", "rtc_1", 0, "x"); return err }()),
	} {
		want := map[string]string{"conflict": localapi.CodeConflict, "gap": localapi.CodeConflict, "call id": localapi.CodeInvalidRequest, "missing": localapi.CodeNotFound}[name]
		if code != want {
			t.Fatalf("%s: %q, want %q", name, code, want)
		}
	}
	page, err := d.client.VoiceHistory(ctx, conv, 0)
	if err != nil || len(page.Calls) != 1 || page.Next != 0 || page.Calls[0].ID != "rtc_1" || page.Calls[0].Text != "Owner: hello\nAgent: *hi*" {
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
	if _, err = d.client.AppendVoice(ctx, child.ID, "rtc_2", 0, "x"); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("child append: %v", err)
	}
	if _, err = d.client.VoiceHistory(ctx, child.ID, 0); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("child history: %v", err)
	}

	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest(method, "/v1/profiles/default/conversations/"+conv+"/voice", strings.NewReader(`{"call_id":"rtc_3","seq":0,"text":"x"}`)))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s voice on the gateway: %d %s", method, w.Code, w.Body)
		}
	}
}
