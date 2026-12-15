package host_test

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// A Resident turning itself Off through the host's task path makes no second
// request and delivers nothing, while another root keeps working.
func TestResidentSelfOffThroughHost(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	var resident atomic.Value
	resident.Store("")
	var residentRequests atomic.Int32
	p := &scripted{answer: func(r provider.Request) (provider.Result, error) {
		if r.Conversation != resident.Load().(string) {
			return provider.Result{Text: "answer to " + lastUser(r)}, nil
		}
		if residentRequests.Add(1) > 1 {
			return provider.Result{Text: "second request after self-Off"}, nil
		}
		code, _ := json.Marshal(map[string]string{"code": "print(stead.resident.turn_off()['mode'])"})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "off", Name: "python_repl", Arguments: code}}}, nil
	}}
	f := newFixture(t, p, python)
	f.withContext(t)
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resident.Store(id)
	f.slackRoute(t, id)
	other := f.create(t, "create", "other")

	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "r1", ConversationID: id, Text: "turn yourself off"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "r1", "completed", "failed", "cancelled", "interrupted")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		status, err := f.e.ResidentControlStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status.Mode == store.ResidentOff && !status.Finishing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %+v", status)
		}
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "r2", ConversationID: id, Text: "still there?"}); err == nil {
		t.Fatal("input admitted while Off")
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "o1", ConversationID: other, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if r := waitWork(t, f.h, "o1", "completed", "failed"); r.WorkStatus != "completed" {
		t.Fatalf("other root %+v", r)
	}
	messages, err := f.e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var cell string
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID == "off" {
			cell = m.Text
		}
	}
	var out struct {
		Stdout string `json:"stdout"`
	}
	if err = json.Unmarshal([]byte(cell), &out); err != nil || out.Stdout != "stopping\n" {
		t.Fatalf("cell %s: %v", cell, err)
	}
	if n := residentRequests.Load(); n != 1 || f.slack.count() != 0 {
		t.Fatalf("resident requests %d, deliveries %v", n, f.slack.sent)
	}
	if _, err = f.e.ResidentControl(ctx, engine.ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOn}); err != nil {
		t.Fatal(err)
	}
	if residentRequests.Load() != 1 {
		t.Fatal("turning On ran the Resident")
	}
}
