package apiserver

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// A notification preview reads exactly the named run: its own final for a
// completed ordinary root, title and metadata only for a failure, and nothing
// for any other run or conversation.
func TestNotificationPreview(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	db := d.host.Store
	// Imported history admits no other history before it.
	if err := db.ImportArchive(ctx, []store.ArchiveConversation{{ID: "old", Messages: []store.Message{{Role: "user", Text: "q", CreatedNS: 1}, {Role: "assistant", Text: "a", CreatedNS: 2}}}}); err != nil {
		t.Fatal(err)
	}
	conv := createLocal(t, d, "notice-1", "")
	start := func(conv, text string) string {
		t.Helper()
		run, _, err := db.StartRunMessage(ctx, conv, store.Message{Role: "user", Text: text, Source: store.Source{Kind: "owner", Via: "local"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	finish := func(run, text string) {
		t.Helper()
		if err := db.FinishRun(ctx, run, "completed", &store.Message{Role: "assistant", Text: text, Source: store.Source{Kind: "assistant"}}); err != nil {
			t.Fatal(err)
		}
	}
	older := start(conv, "owner question one")
	if _, err := db.AppendBatch(ctx, conv, []store.Message{{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"hidden code"}`, Source: store.Source{Kind: "assistant"}, RunID: older}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AppendBatch(ctx, conv, []store.Message{{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: `{"stdout":"hidden output"}`, Source: store.Source{Kind: "tool"}, RunID: older}}); err != nil {
		t.Fatal(err)
	}
	finish(older, "older answer")
	newer := start(conv, "owner question two")
	finish(newer, "newer answer")
	long := strings.Repeat("界", limits.MaxTextBytes)
	big := start(conv, "long")
	finish(big, long)
	failed := start(conv, "failing question")
	if err := db.FailRun(ctx, failed, store.FailureModelProvider); err != nil {
		t.Fatal(err)
	}
	running := start(conv, "still running")

	title := ""
	if list, err := d.client.Conversations(ctx, "", 50, ""); err != nil || len(list.Conversations) != 1 {
		t.Fatalf("list %+v %v", list, err)
	} else {
		title = list.Conversations[0].Title
	}
	path := func(conv, run string) string {
		return "/v1/profiles/default/conversations/" + conv + "/runs/" + run + "/notification-preview"
	}
	for run, want := range map[string]string{older: "older answer", newer: "newer answer"} {
		p, err := d.client.NotificationPreview(ctx, conv, run)
		if err != nil || p.ConversationID != conv || p.RunID != run || p.Status != "completed" || p.Title != title || title != "notice-1" ||
			p.Origin != localapi.OriginLocal || p.Resident || p.Text == nil || p.Text.Text != want || p.Text.Truncated {
			t.Fatalf("preview %s = %+v %v", want, p, err)
		}
		_, body := raw(t, d, http.MethodGet, path(conv, run), "")
		for _, leak := range []string{"owner question", "hidden code", "hidden output", "still running"} {
			if bytes.Contains(body, []byte(leak)) {
				t.Fatalf("preview carries %q: %s", leak, body)
			}
		}
	}
	if p, err := d.client.NotificationPreview(ctx, conv, big); err != nil || !p.Text.Truncated || p.Text.Bytes != len(long) || len(p.Text.Text) > limits.MaxTextBytes || !strings.HasPrefix(long, p.Text.Text) {
		t.Fatalf("long preview %d bytes, %v", len(p.Text.Text), err)
	}
	p, err := d.client.NotificationPreview(ctx, conv, failed)
	if err != nil || p.Status != "failed" || p.Title != title || p.Resident || p.Text != nil {
		t.Fatalf("failed preview %+v %v", p, err)
	}
	if _, body := raw(t, d, http.MethodGet, path(conv, failed), ""); bytes.Contains(body, []byte(store.FailureModelProvider)) || bytes.Contains(body, []byte("failing question")) {
		t.Fatalf("failed preview carries details: %s", body)
	}

	other := createLocal(t, d, "notice-2", "")
	otherRun := start(other, "elsewhere")
	finish(otherRun, "other answer")
	cancelled := start(other, "cancel me")
	if err := db.FinishRun(ctx, cancelled, "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	// A final row that belongs to another run is never shown.
	misfiled := start(other, "misfiled")
	finish(misfiled, "misfiled answer")
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err = rawDB.Exec(`UPDATE runs SET final_message_id=(SELECT final_message_id FROM runs WHERE id=?) WHERE id=?`, otherRun, misfiled); err != nil {
		t.Fatal(err)
	}

	resident, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	residentRun := func() string {
		t.Helper()
		run, _, err := db.StartResidentRunMessage(ctx, resident, store.Message{Role: "user", Text: "resident input", Source: store.Source{Kind: "owner", Via: "local"}}, "local:"+time.Now().String(), 1, true)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	residentDone := residentRun()
	finish(residentDone, "resident answer")
	residentFailed := residentRun()
	if err = db.FailRun(ctx, residentFailed, store.FailureModelProvider); err != nil {
		t.Fatal(err)
	}
	if p, err := d.client.NotificationPreview(ctx, resident, residentFailed); err != nil || p.Status != "failed" || p.Title != "Resident" || !p.Resident || p.Text != nil {
		t.Fatalf("Resident failure preview %+v %v", p, err)
	}

	child, err := d.host.Tasks.Spawn(ctx, conv, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	childRun := ""
	for deadline := time.Now().Add(10 * time.Second); childRun == ""; time.Sleep(10 * time.Millisecond) {
		if run, status, err := db.LatestRun(ctx, child.ID); err == nil && status == "completed" {
			childRun = run
		} else if time.Now().After(deadline) {
			t.Fatalf("child run %s %v", status, err)
		}
	}

	for name, c := range map[string][2]string{
		"unknown conversation": {"missing", older},
		"unknown run":          {conv, "missing"},
		"other conversation":   {other, older},
		"running":              {conv, running},
		"cancelled":            {other, cancelled},
		"misfiled final":       {other, misfiled},
		"completed Resident":   {resident, residentDone},
		"child":                {child.ID, childRun},
		"archive":              {store.ArchiveConversationID("old"), older},
	} {
		if p, err := d.client.NotificationPreview(ctx, c[0], c[1]); apiCode(err) != localapi.CodeNotFound {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}

	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1", State: func() string { return "running" }})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path(conv, older), nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "unknown local API route") {
		t.Fatalf("gateway preview %d %s", w.Code, w.Body)
	}
}
