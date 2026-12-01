package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type heartbeatProvider struct {
	started, release chan struct{}
	requests         chan provider.Request
	workerStarted    chan struct{}
}

func (p *heartbeatProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	p.requests <- r
	if p.workerStarted != nil && r.Messages[len(r.Messages)-1].Text == "occupy worker" {
		close(p.workerStarted)
		<-ctx.Done()
		return provider.Result{}, ctx.Err()
	}
	if len(r.Messages) == 1 {
		close(p.started)
		select {
		case <-p.release:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
		return provider.Result{Text: "stale final"}, nil
	}
	return provider.Result{Text: "heartbeat handled"}, nil
}

func TestHeartbeatSteersSameRunWhileFollowUpWaitsAndReceiptsSettle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := taskEngine(t)
	bridge := &heartbeatProvider{started: make(chan struct{}), release: make(chan struct{}), requests: make(chan provider.Request, 20)}
	e.Provider = bridge
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		answer, err := e.Respond(ctx, parent, "initial")
		if err == nil && answer != "heartbeat handled" {
			t.Errorf("stale completion published %q", answer)
		}
		done <- err
	}()
	select {
	case <-bridge.started:
	case <-ctx.Done():
		t.Fatal("provider not running")
	}
	now := time.Now()
	// A direct run outside tasks answers to the conversation itself (its
	// destination without a resolver); only work answered there is steered.
	steer, err := e.Tasks.Schedule(ctx, tasks.JobSpec{Name: "steer", Prompt: "steering heartbeat", Kind: "heartbeat", ConversationID: parent, Destination: parent, Interval: time.Hour, At: now, Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	follow, err := e.Tasks.Schedule(ctx, tasks.JobSpec{Name: "follow", Prompt: "follow up heartbeat", Kind: "heartbeat", ConversationID: parent, Interval: time.Hour, At: now, Timezone: "UTC", DeliveryMode: "follow_up"})
	if err != nil {
		t.Fatal(err)
	}
	// Start claims may briefly race the safe point, so allow busy claims to requeue
	// before releasing the model. Neither can append input while the call is blocked.
	if err = e.Tasks.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		occurrences, err := e.Tasks.Occurrences(ctx, steer.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(occurrences) == 1 && occurrences[0].Status == "pending" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("heartbeat not admitted")
		}
	}
	messages, err := e.Store.Messages(ctx, parent)
	if err != nil || len(messages) != 1 {
		t.Fatalf("heartbeat executed outside safe point %+v %v", messages, err)
	}
	close(bridge.release)
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("active run deadlocked")
	}
	for {
		steering, err := e.Tasks.Occurrences(ctx, steer.ID)
		if err != nil {
			t.Fatal(err)
		}
		following, err := e.Tasks.Occurrences(ctx, follow.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(steering) == 1 && steering[0].Status == "completed" && len(following) == 1 && following[0].Status == "completed" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("receipts did not settle steer=%+v follow=%+v", steering, following)
		}
	}
	var sawSteer, sawFollow bool
	for len(bridge.requests) > 0 {
		request := <-bridge.requests
		if len(request.Messages) == 2 && request.Messages[1].Text == "[heartbeat steer]\n"+routeLocalOwner+"\n\nsteering heartbeat" {
			sawSteer = true
		}
		if request.Messages[len(request.Messages)-1].Text == "[heartbeat follow]\n"+routeLocal+"\n\nfollow up heartbeat" {
			sawFollow = true
			if len(request.Messages) < 4 {
				t.Fatal("follow up did not wait for final answer")
			}
		}
		for _, m := range request.Messages {
			if strings.Contains(m.Text, "stale final") {
				t.Fatal("stale final persisted")
			}
		}
	}
	if !sawSteer || !sawFollow {
		t.Fatalf("missing mode coverage steer=%v follow=%v", sawSteer, sawFollow)
	}
}

func TestModelJobAPISeparatesUserOwnership(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	user, err := e.Tasks.Schedule(ctx, tasks.JobSpec{Name: "user heartbeat", Prompt: "synthetic", Kind: "heartbeat", ConversationID: root, Source: "user", Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.taskCapability(ctx, root, "jobs.list", json.RawMessage(`{}`))
	if err != nil || string(raw) != "[]" {
		t.Fatalf("user schedule exposed %s %v", raw, err)
	}
	for _, method := range []string{"jobs.update", "jobs.pause", "jobs.resume", "jobs.cancel", "jobs.occurrences"} {
		args, _ := json.Marshal(map[string]string{"job_id": user.ID})
		if _, err = e.taskCapability(ctx, root, method, args); err == nil {
			t.Fatalf("model may %s user job", method)
		}
	}
	if _, err = e.taskCapability(ctx, root, "jobs.schedule", json.RawMessage(`{"name":"forged","prompt":"synthetic","kind":"heartbeat","source":"user"}`)); err == nil {
		t.Fatal("model forged user ownership")
	}
}

func TestSteeredHeartbeatReceiptDoesNotDuplicateForegroundDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := taskEngine(t)
	if err := e.Tasks.Close(); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan tasks.Delivery, 4)
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "delivery.sqlite"), Engine: e, Workers: 1, PollInterval: time.Millisecond, Deliver: func(_ context.Context, d tasks.Delivery) error { delivered <- d; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	e.Tasks = service
	bridge := &heartbeatProvider{started: make(chan struct{}), release: make(chan struct{}), requests: make(chan provider.Request, 20), workerStarted: make(chan struct{})}
	e.Provider = bridge
	// Keep the worker occupied elsewhere: this isolates an actual steered
	// receipt from the separate busy-claim/final-boundary race.
	worker, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Enqueue(ctx, worker, "occupy", "occupy worker", store.Source{}); err != nil {
		t.Fatal(err)
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-bridge.workerStarted:
	case <-ctx.Done():
		t.Fatal("worker not occupied")
	}
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, root, "initial"); done <- err }()
	select {
	case <-bridge.started:
	case <-ctx.Done():
		t.Fatal("foreground not started")
	}
	job, err := service.Schedule(ctx, tasks.JobSpec{Name: "steer", Prompt: "steering heartbeat", Kind: "heartbeat", ConversationID: root, Destination: root, Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		occurrences, err := service.Occurrences(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(occurrences) == 1 && occurrences[0].Status == "pending" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("not admitted")
		}
	}
	close(bridge.release)
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("foreground did not finish")
	}
	for {
		occurrences, err := service.Occurrences(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(occurrences) == 1 && occurrences[0].Status == "completed" {
			if occurrences[0].DeliveryStatus != "" {
				t.Fatalf("duplicate delivery admitted %+v", occurrences[0])
			}
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("receipt not reconciled")
		}
	}
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 0 {
		t.Fatalf("steering generated %d duplicate deliveries", len(delivered))
	}
}

func TestAgentMessageDefaultsToSteeringBusyParent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e := taskEngine(t)
	bridge := &heartbeatProvider{started: make(chan struct{}), release: make(chan struct{}), requests: make(chan provider.Request, 10)}
	e.Provider = bridge
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, parent, "sender", "do not dispatch fixture")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		answer, err := e.Respond(ctx, parent, "initial")
		if err == nil && answer != "heartbeat handled" {
			t.Errorf("busy parent ignored message %q", answer)
		}
		done <- err
	}()
	select {
	case <-bridge.started:
	case <-ctx.Done():
		t.Fatal("parent not running")
	}
	message, err := e.Tasks.Send(ctx, child.ID, parent, "message:1", "child progress message")
	if err != nil {
		t.Fatal(err)
	}
	close(bridge.release)
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("message did not steer parent")
	}
	status, _, err := e.Store.InputReceipt(ctx, "task:"+message.ID)
	if err != nil || status != "completed" {
		t.Fatalf("message receipt %q %v", status, err)
	}
	history, err := e.Store.Messages(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 3 || !strings.HasPrefix(history[1].Text, "child progress message\n"+routeLocalOwner+"\nnote: your final text does not answer the sender") || history[2].Text != "heartbeat handled" {
		t.Fatalf("message was not appended to foreground %+v", history)
	}
}
