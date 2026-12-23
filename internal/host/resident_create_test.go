package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
)

// residentFixture resolves provider/model selectors literally and counts
// provider requests; HOME is the fixture home, the Resident's directory.
func residentFixture(t *testing.T) (*fixture, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	f := newFixture(t, &scripted{answer: func(provider.Request) (provider.Result, error) {
		requests.Add(1)
		return provider.Result{Text: "unexpected"}, nil
	}}, "")
	t.Setenv("HOME", f.home)
	f.e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		p, m, _ := strings.Cut(selector, "/")
		return p, m, nil
	}
	return f, &requests
}

func residentRequest(request string) host.ResidentCreateRequest {
	settings := store.DefaultResidentSettings()
	settings.Prompt = "Be brief."
	settings.Agreement = true
	return host.ResidentCreateRequest{RequestID: request, Name: "Resident", Provider: "anthropic", Model: "claude-test", Thinking: "high", Settings: settings}
}

func TestCreateResidentIsIdempotentAndStartsNothing(t *testing.T) {
	ctx := context.Background()
	f, requests := residentFixture(t)
	req := residentRequest("res-1")
	first, err := f.h.CreateResident(ctx, req)
	if err != nil || first.Status != host.ReceiptSettled || first.Type != host.CommandResidentCreate || first.Duplicate {
		t.Fatalf("create %+v %v", first, err)
	}
	if id, err := f.e.Store.ResidentID(ctx); err != nil || id != first.ConversationID {
		t.Fatalf("resident %q %v", id, err)
	}
	state, err := f.e.Store.Resident(ctx, first.ConversationID)
	if err != nil || state.Mode != store.ResidentOn || state.Epoch != 1 || state.Settings != req.Settings {
		t.Fatalf("state %+v %v", state, err)
	}
	home, _ := filepath.EvalSymlinks(f.home)
	session, err := f.e.Sessions.Get(ctx, first.ConversationID)
	if err != nil || session.Name != "Resident" || session.Provider != "anthropic" || session.Model != "claude-test" || session.Thinking != "high" || session.CWD != home {
		t.Fatalf("session %+v %v", session, err)
	}
	again, err := f.h.CreateResident(ctx, req)
	if err != nil || !again.Duplicate || again.ConversationID != first.ConversationID || again.CommandID != first.CommandID {
		t.Fatalf("retry %+v %v", again, err)
	}
	other := req
	other.Settings.Prompt = "Be verbose."
	if _, err = f.h.CreateResident(ctx, other); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("same request, other payload: %v", err)
	}
	// Nothing ran or was queued, before or after a quiet period.
	time.Sleep(50 * time.Millisecond)
	messages, err := f.e.Store.Messages(ctx, first.ConversationID)
	if err != nil || len(messages) != 0 {
		t.Fatalf("messages %d %v", len(messages), err)
	}
	if pending, _, err := f.h.QueueCounts(ctx, first.ConversationID); err != nil || pending != 0 {
		t.Fatalf("queued %d %v", pending, err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("provider requests %d", n)
	}
	if run, _, err := f.e.Store.LatestRun(ctx, first.ConversationID); err != nil || run != "" {
		t.Fatalf("run %q %v", run, err)
	}
}

func TestCreateResidentSingletonUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	f, _ := residentFixture(t)
	const n = 8
	receipts := make([]host.Receipt, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			receipts[i], errs[i] = f.h.CreateResident(ctx, residentRequest(fmt.Sprintf("race-%d", i)))
		})
	}
	wg.Wait()
	winner := ""
	for i, err := range errs {
		if err == nil {
			if winner != "" {
				t.Fatalf("two Residents: %s and %s", winner, receipts[i].ConversationID)
			}
			winner = receipts[i].ConversationID
		}
	}
	if winner == "" {
		t.Fatalf("no Resident: %v", errs)
	}
	for i, err := range errs {
		if err == nil {
			continue
		}
		var exists *host.ResidentExistsError
		if !errors.As(err, &exists) || exists.ID != winner || !errors.Is(err, host.ErrConflict) {
			t.Fatalf("loser %d: %v", i, err)
		}
		if r, err := f.h.Receipt(ctx, fmt.Sprintf("race-%d", i)); err != nil || r.Status != host.ReceiptRejected {
			t.Fatalf("loser receipt %+v %v", r, err)
		}
	}
	if list, err := f.e.Sessions.List(ctx, false); err != nil || len(list) != 1 {
		t.Fatalf("sessions %+v %v", list, err)
	}
}

func TestCreateResidentRejectsWithoutCreating(t *testing.T) {
	ctx := context.Background()
	f, _ := residentFixture(t)
	auth := errors.New("auth_required: log in to anthropic")
	f.e.ValidateModel = func(_ context.Context, p, _, _ string) error {
		if p == "anthropic" {
			return auth
		}
		return nil
	}
	cases := map[string]func(*host.ResidentCreateRequest){
		"no-model":     func(r *host.ResidentCreateRequest) { r.Model = "" },
		"no-provider":  func(r *host.ResidentCreateRequest) { r.Provider = "" },
		"non-api":      func(r *host.ResidentCreateRequest) { r.Provider = "test" },
		"auth":         func(*host.ResidentCreateRequest) {},
		"bad-settings": func(r *host.ResidentCreateRequest) { r.Provider, r.Settings = "openai-codex", store.ResidentSettings{} },
	}
	for name, change := range cases {
		req := residentRequest(name)
		change(&req)
		if _, err := f.h.CreateResident(ctx, req); !errors.Is(err, host.ErrInvalid) || errors.Is(err, sessions.ErrResident) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := f.e.Store.ResidentID(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a Resident was created: %v", err)
	}
	// An ordinary root holding the name is a name conflict, not a Resident.
	f.create(t, "ordinary", "Resident")
	req := residentRequest("named")
	req.Provider = "openai-codex"
	_, err := f.h.CreateResident(ctx, req)
	var exists *host.ResidentExistsError
	if !errors.Is(err, host.ErrConflict) || errors.As(err, &exists) {
		t.Fatalf("name taken: %v", err)
	}
	if list, err := f.e.Sessions.List(ctx, false); err != nil || len(list) != 1 {
		t.Fatalf("sessions %+v %v", list, err)
	}
}

func TestMissingSignInReadsAsOneSentence(t *testing.T) {
	ctx := context.Background()
	f, _ := residentFixture(t)
	script := filepath.Join(t.TempDir(), "bridge.sh")
	const message = "Not signed in to Claude. Run: stead auth login"
	if err := os.WriteFile(script, []byte(`read -r request; echo '{"id":"request-1","ok":false,"error":{"code":"auth_required","message":"`+message+`"}}'`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.e.ValidateModel = (&provider.Bridge{Node: "/bin/sh", Script: script}).ValidateAuthorization
	_, conversation := f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "c", Name: "First"})
	_, resident := f.h.CreateResident(ctx, residentRequest("r"))
	for name, err := range map[string]error{"conversation": conversation, "resident": resident} {
		if !errors.Is(err, host.ErrInvalid) || !errors.Is(err, host.ErrSignIn) || err.Error() != message {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInterruptedResidentCreateRecoversByAllocatedID(t *testing.T) {
	ctx := context.Background()
	f, _ := residentFixture(t)
	pending := func(request, id string) host.ResidentCreateRequest {
		req := residentRequest(request)
		r := host.Receipt{RequestID: request, CommandID: "x", Type: host.CommandResidentCreate, ConversationID: id, Status: host.ReceiptPending, Name: req.Name, Digest: host.ResidentCreateDigest(req), CreatedAt: time.Now().UTC()}
		raw, _ := json.Marshal(r)
		if err := f.e.Store.PutState(ctx, "host/v1/request/"+request, raw); err != nil {
			t.Fatal(err)
		}
		return req
	}
	// Crash before the store commit: the lookup stays pending, the retry creates that ID once.
	fresh := "fedcba9876543210fedcba9876543210"
	req := pending("p1", fresh)
	if r, err := f.h.Receipt(ctx, "p1"); err != nil || r.Status != host.ReceiptPending {
		t.Fatalf("uncommitted create must stay pending: %+v %v", r, err)
	}
	if r, err := f.h.CreateResident(ctx, req); err != nil || r.ConversationID != fresh || r.Status != host.ReceiptSettled {
		t.Fatalf("recreate %+v %v", r, err)
	}
	// Crash after the store commit: the lookup settles to exactly that Resident.
	f2, _ := residentFixture(t)
	f = f2
	committed := "0123456789abcdef0123456789abcdef"
	req = pending("p2", committed)
	if _, err := f.e.Sessions.CreateResident(ctx, sessions.CreateOptions{ID: committed, Name: req.Name, CWD: f.home, Provider: req.Provider, Model: req.Model, Thinking: req.Thinking}, req.Settings); err != nil {
		t.Fatal(err)
	}
	if r, err := f.h.Receipt(ctx, "p2"); err != nil || r.Status != host.ReceiptSettled || r.ConversationID != committed {
		t.Fatalf("receipt lookup must resolve the committed Resident: %+v %v", r, err)
	}
	if r, err := f.h.CreateResident(ctx, req); err != nil || r.ConversationID != committed || !r.Duplicate {
		t.Fatalf("retry %+v %v", r, err)
	}
}

// model.set on a Resident that is Off, or goes Off during the selection
// check, is read-only rather than an invalid request.
func TestResidentModelSetWhileOffIsReadOnly(t *testing.T) {
	ctx := context.Background()
	f, _ := residentFixture(t)
	created, err := f.h.CreateResident(ctx, residentRequest("res"))
	if err != nil {
		t.Fatal(err)
	}
	id := created.ConversationID
	if _, err = f.h.SetModel(ctx, host.ModelRequest{RequestID: "m1", ConversationID: id, Provider: "openai-codex", Model: "gpt-test"}); err != nil {
		t.Fatalf("model.set while On: %v", err)
	}
	stopDuringCheck := true
	f.e.ValidateModel = func(ctx context.Context, _, _, _ string) error {
		if stopDuringCheck {
			stopDuringCheck = false
			if err := f.e.BeginResidentStop(ctx, id, 1); err != nil {
				return err
			}
			return f.e.FinishResidentStop(ctx, id, 1)
		}
		return nil
	}
	for _, request := range []string{"race", "off"} {
		_, err = f.h.SetModel(ctx, host.ModelRequest{RequestID: request, ConversationID: id, Provider: "anthropic", Model: "claude-other"})
		if errors.Is(err, host.ErrInvalid) || !(errors.Is(err, store.ErrResidentNotOn) || errors.Is(err, engine.ErrResidentOff)) {
			t.Fatalf("%s: %v", request, err)
		}
	}
	if session, err := f.e.Sessions.Get(ctx, id); err != nil || session.Model != "gpt-test" {
		t.Fatalf("session %+v %v", session, err)
	}
}
