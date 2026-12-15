package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

func TestResidentMessageUsageErrorsSendNothing(t *testing.T) {
	home := t.TempDir()
	for _, args := range [][]string{nil, {"send", "x"}, {"message"}, {"message", "a", "b"}, {"message", "  "}, {"message", "-"}} {
		err := residentCommand(context.Background(), append(args, "--home", home), strings.NewReader("x\xffy"), io.Discard)
		var exit exitError
		if !errors.As(err, &exit) || exit.code != exitUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// One daemon, synthetic home: no Resident, On (admitted once, verbatim,
// duplicate on retry), ordinary conversations untouched, Off refuses.
func TestResidentMessageAdmitsOnlyToAnOnResident(t *testing.T) {
	home, c := daemonHome(t, false)
	errc := make(chan error, 1)
	go func() { errc <- runtimeCommand("daemon", home, c, "", "") }()
	waitRunning(t, home, errc)
	t.Cleanup(func() {
		service.Request(context.Background(), home, "stop")
		select {
		case <-errc:
		case <-time.After(30 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	ctx := context.Background()
	send := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := residentCommand(ctx, append([]string{"message", "--home", home}, args...), strings.NewReader(""), &out)
		return untimed(out.String()), err
	}
	client, _, err := profileAPI(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ordinary, err := client.CreateConversation(ctx, "ordinary-create", localapi.CreateConversationPayload{Name: "ordinary", CWD: home})
	if err != nil {
		t.Fatal(err)
	}

	if _, err = client.Submit(ctx, "foreign", ordinary.ConversationID, "ordinary input", localapi.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	if out, err := send("--request", "foreign", "hello"); err == nil || !strings.Contains(err.Error(), "no Resident in this profile; nothing was sent or queued") || out != "" {
		t.Fatalf("no Resident: %q %v", out, err)
	}
	conflict := func(request, text string) {
		t.Helper()
		if out, err := send("--request", request, text); err == nil || !strings.Contains(err.Error(), "request "+request+" was already used") || out != "" {
			t.Fatalf("reuse of %s: %q %v", request, out, err)
		}
	}

	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	resident, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	text := "it's \"quoted\" $HOME `id`; rm -rf / && echo *\nsecond line"
	out, err := send("--request", "r-1", text)
	if err != nil || !strings.HasPrefix(out, "queued: Resident "+resident+" request r-1 work ") || !strings.Contains(out, "its reply is not printed here") {
		t.Fatalf("On: %q %v", out, err)
	}
	if out, err = send("--request", "r-1", "--json", text); err != nil || !strings.Contains(out, `"duplicate":true`) || !strings.Contains(out, `"request_id":"r-1"`) {
		t.Fatalf("retry: %q %v", out, err)
	}
	conflict("foreign", text)
	conflict("r-1", text+" changed")
	waitSettled(t, client, "r-1")
	waitSettled(t, client, "foreign")
	history, err := db.Messages(ctx, resident)
	if err != nil {
		t.Fatal(err)
	}
	var owner []string
	for _, m := range history {
		if m.Role == "user" {
			owner = append(owner, m.Text)
		}
	}
	if len(owner) != 1 || owner[0] != text {
		t.Fatalf("Resident inputs %q", owner)
	}
	rows, err := db.Messages(ctx, ordinary.ConversationID)
	if err != nil || len(rows) == 0 || rows[0].Text != "ordinary input" {
		t.Fatalf("ordinary conversation: %+v %v", rows, err)
	}
	for _, m := range rows {
		if m.Role == "user" && m.Text != "ordinary input" {
			t.Fatalf("Resident message reached the ordinary conversation: %q", m.Text)
		}
	}
	list, err := client.Conversations(ctx, "", 50, "")
	if err != nil || len(list.Conversations) != 2 {
		t.Fatalf("conversations %+v %v", list.Conversations, err)
	}

	if err = db.TransitionResident(ctx, resident, 1, store.ResidentOn, store.ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if err = db.TransitionResident(ctx, resident, 1, store.ResidentStopping, store.ResidentOff); err != nil {
		t.Fatal(err)
	}
	if out, err = send("--request", "r-2", "after off"); err == nil || !strings.Contains(err.Error(), "the Resident is off; nothing was sent or queued") || out != "" {
		t.Fatalf("Off: %q %v", out, err)
	}
	if _, err = client.Receipt(ctx, "r-2"); apiStatus(err) != 404 {
		t.Fatalf("Off left a receipt: %v", err)
	}
	if out, err = send("--request", "r-1", text); err != nil || !strings.HasPrefix(out, "duplicate: Resident "+resident+" request r-1 ") {
		t.Fatalf("accepted request replayed while Off: %q %v", out, err)
	}
	conflict("r-1", text+" changed")
	conflict("foreign", text)
	if err = db.TransitionResident(ctx, resident, 1, store.ResidentOff, store.ResidentOn); err != nil {
		t.Fatal(err)
	}
	conflict("r-1", text)
	if history, err = db.Messages(ctx, resident); err != nil {
		t.Fatal(err)
	}
	inputs := 0
	for _, m := range history {
		if m.Role == "user" {
			inputs++
		}
	}
	if inputs != 1 {
		t.Fatalf("Resident inputs after refusals: %d", inputs)
	}
}

func waitSettled(t *testing.T, client *localclient.Client, request string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		receipt, err := client.Receipt(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		switch receipt.WorkStatus {
		case "completed", "failed", "cancelled", "interrupted":
			return
		}
	}
	t.Fatalf("work %s never settled", request)
}

func apiStatus(err error) int {
	var apiErr *localclient.Error
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}
