package slack

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type modelTestHandler struct {
	testHandler
	selection [3]string
	sets      [][4]string
}

func (h *modelTestHandler) ConversationModel(_ context.Context, id string) (string, string, string, error) {
	if id != "conversation-1" {
		return "", "", "", errors.New("unexpected conversation")
	}
	return h.selection[0], h.selection[1], h.selection[2], nil
}

func (h *modelTestHandler) SetConversationModel(ctx context.Context, id, provider, model, thinking string) error {
	h.sets = append(h.sets, [4]string{id, provider, model, thinking})
	if model == "slow/model" {
		<-ctx.Done()
		return ctx.Err()
	}
	if model != "openai-codex/gpt-6-astra" {
		return errors.New("model is not in the pinned provider catalog")
	}
	h.selection = [3]string{"openai-codex", "gpt-6-astra", thinking}
	return nil
}

func modelCommand(t *testing.T, s *Service, id, text string) string {
	t.Helper()
	ctx := context.Background()
	accept(t, s, inbound{Kind: "command", EventID: "slash/" + id, Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Direct: true, Text: text})
	q, err := s.ledger.next(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := s.control(ctx, &q)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.finish(ctx, q, reply, false); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestModelControlShowsAndSwitchesCurrentRoute(t *testing.T) {
	ctx := context.Background()
	h := &modelTestHandler{selection: [3]string{"kimi-coding", "k3", ""}}
	s, err := New(Config{BotToken: "test-bot-secret", AppToken: "test-app-secret", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(t.TempDir(), "slack.sqlite"), APIURL: apiFixture(t).URL + "/"}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if reply := modelCommand(t, s, "m0", "model"); !strings.HasPrefix(reply, "No bound session here.") {
		t.Fatalf("unbound reply %q", reply)
	}
	r, err := s.resolve(ctx, event("e1", "100", "", "first"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.bind(ctx, "TOWNER/D123/", r); err != nil {
		t.Fatal(err)
	}
	if reply := modelCommand(t, s, "m1", "model"); reply != "Route "+r.ID+" model: kimi-coding/k3, thinking default." {
		t.Fatalf("show reply %q", reply)
	}
	if reply := modelCommand(t, s, "m2", "model  openai-codex/gpt-6-astra   xhigh"); !strings.HasPrefix(reply, "Route "+r.ID+" switched to openai-codex/gpt-6-astra, thinking xhigh. Applies from the next run") {
		t.Fatalf("switch reply %q", reply)
	}
	if reply := modelCommand(t, s, "m3", "model kimi-coding/missing"); reply != "Model not changed: model is not in the pinned provider catalog" {
		t.Fatalf("rejected reply %q", reply)
	}
	if reply := modelCommand(t, s, "m4", "model a b c"); reply != modelUsage {
		t.Fatalf("usage reply %q", reply)
	}
	want := [][4]string{{"conversation-1", "", "openai-codex/gpt-6-astra", "xhigh"}, {"conversation-1", "", "kimi-coding/missing", ""}}
	if len(h.sets) != len(want) || h.sets[0] != want[0] || h.sets[1] != want[1] {
		t.Fatalf("switch calls %+v", h.sets)
	}
	if !strings.Contains(modelCommand(t, s, "m5", "help"), "/stead model") {
		t.Fatal("help omits model control")
	}
}

func TestModelControlWithoutModelHandler(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	if reply := modelCommand(t, s, "m1", "model"); reply != "Model switching is unavailable in this runtime." {
		t.Fatalf("reply %q", reply)
	}
}

func TestModelControlTimesOutSlowValidation(t *testing.T) {
	ctx := context.Background()
	previous := modelSwitchTimeout
	modelSwitchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { modelSwitchTimeout = previous })
	h := &modelTestHandler{selection: [3]string{"kimi-coding", "k3", ""}}
	s, err := New(Config{BotToken: "test-bot-secret", AppToken: "test-app-secret", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(t.TempDir(), "slack.sqlite"), APIURL: apiFixture(t).URL + "/"}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r, err := s.resolve(ctx, event("e1", "100", "", "first"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.bind(ctx, "TOWNER/D123/", r); err != nil {
		t.Fatal(err)
	}
	if reply := modelCommand(t, s, "slow", "model slow/model"); !strings.HasPrefix(reply, "Model not changed: validation did not finish within 50ms.") {
		t.Fatalf("slow reply %q", reply)
	}
	if reply := modelCommand(t, s, "after", "model"); reply != "Route "+r.ID+" model: kimi-coding/k3, thinking default." {
		t.Fatalf("controls stalled or selection changed: %q", reply)
	}
}
