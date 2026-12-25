package host_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
)

func TestResidentHostRules(t *testing.T) {
	ctx := context.Background()

	t.Run("SetConversationBackground_refuses_Resident", func(t *testing.T) {
		f := newFixture(t, &scripted{}, "")
		ordID, err := f.e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-ord", ConversationID: ordID, Background: true}); err != nil {
			t.Fatalf("ordinary root SetConversationBackground failed: %v", err)
		}
		resID, err := f.e.Store.CreateResident(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-res", ConversationID: resID, Background: true}); !errors.Is(err, host.ErrUnsupported) {
			t.Fatalf("Resident SetConversationBackground: got %v, want ErrUnsupported", err)
		}
	})

	t.Run("ControlJob_fenced_when_Resident_Stopping_or_Off", func(t *testing.T) {
		f := newFixture(t, &scripted{}, "")
		resID, err := f.e.Store.CreateResident(ctx)
		if err != nil {
			t.Fatal(err)
		}
		jobID, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-1",
			ID:        resID,
			Name:      "pulse",
			Prompt:    "check",
			Epoch:     1,
			Interval:  5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("ScheduleResidentHeartbeat On: %v", err)
		}
		if _, err := f.h.ControlJob(ctx, host.JobRequest{RequestID: "pause-on", Type: host.CommandJobPause, JobID: jobID}); err != nil {
			t.Fatalf("ControlJob pause while On: %v", err)
		}
		if err := f.e.BeginResidentStop(ctx, resID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.ControlJob(ctx, host.JobRequest{RequestID: "resume-stopping", Type: host.CommandJobResume, JobID: jobID}); !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("ControlJob resume while Stopping: got %v, want ErrResidentOff", err)
		}
		if err := f.e.FinishResidentStop(ctx, resID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.ControlJob(ctx, host.JobRequest{RequestID: "cancel-off", Type: host.CommandJobCancel, JobID: jobID}); !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("ControlJob cancel while Off: got %v, want ErrResidentOff", err)
		}
	})

	t.Run("ScheduleResidentHeartbeat_epoch_and_mode_guards", func(t *testing.T) {
		f := newFixture(t, &scripted{}, "")
		ordID, err := f.e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		resID, err := f.e.Store.CreateResident(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-ord", ID: ordID, Name: "p", Prompt: "check", Epoch: 1, Interval: 5 * time.Minute,
		}); !errors.Is(err, host.ErrStaleResident) {
			t.Fatalf("non-Resident ScheduleResidentHeartbeat: got %v, want ErrStaleResident", err)
		}
		if _, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-wrong-ep", ID: resID, Name: "p", Prompt: "check", Epoch: 99, Interval: 5 * time.Minute,
		}); !errors.Is(err, host.ErrStaleResident) {
			t.Fatalf("wrong-epoch ScheduleResidentHeartbeat: got %v, want ErrStaleResident", err)
		}
		jobID, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-ok", ID: resID, Name: "p", Prompt: "check", Epoch: 1, Interval: 5 * time.Minute,
		})
		if err != nil || jobID == "" {
			t.Fatalf("ScheduleResidentHeartbeat On: id=%q err=%v", jobID, err)
		}
		if err := f.e.BeginResidentStop(ctx, resID, 1); err != nil {
			t.Fatal(err)
		}
		if err := f.e.FinishResidentStop(ctx, resID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-off", ID: resID, Name: "p", Prompt: "check", Epoch: 1, Interval: 5 * time.Minute,
		}); !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("Off ScheduleResidentHeartbeat: got %v, want ErrResidentOff", err)
		}
		again, err := f.h.ScheduleResidentHeartbeat(ctx, host.ResidentHeartbeatRequest{
			RequestID: "hb-ok", ID: resID, Name: "p", Prompt: "check", Epoch: 1, Interval: 5 * time.Minute,
		})
		if err != nil || again != jobID {
			t.Fatalf("idempotent repeat while Off: got (%q, %v), want (%q, nil)", again, err, jobID)
		}
	})

	t.Run("VoiceInput_to_Resident_requires_epoch", func(t *testing.T) {
		f := newFixture(t, &scripted{}, "")
		resID, err := f.e.Store.CreateResident(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.h.SendInput(ctx, host.InputRequest{
			RequestID:      "voice-no-epoch",
			ConversationID: resID,
			Text:           "hello by voice",
			Voice:          true,
		})
		if !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("voice without epoch: got %v, want ErrResidentOff", err)
		}
		_, err = f.h.SendInput(ctx, host.InputRequest{
			RequestID:      "voice-bad-epoch",
			ConversationID: resID,
			Text:           "hello by voice",
			Voice:          true,
			ResidentEpoch:  99,
		})
		if !errors.Is(err, engine.ErrResidentOff) {
			t.Fatalf("voice wrong epoch: got %v, want ErrResidentOff", err)
		}
		r, err := f.h.SendInput(ctx, host.InputRequest{
			RequestID:      "voice-ok",
			ConversationID: resID,
			Text:           "hello by voice",
			Voice:          true,
			ResidentEpoch:  1,
		})
		if err != nil || r.Status == host.ReceiptRejected {
			t.Fatalf("voice matching epoch: receipt=%+v err=%v", r, err)
		}
	})

	t.Run("Resident_is_never_default_slackRouted", func(t *testing.T) {
		f := newFixture(t, &scripted{}, "")
		resID, err := f.e.Store.CreateResident(ctx)
		if err != nil {
			t.Fatal(err)
		}
		origin, err := f.h.Origin(ctx, resID)
		if err != nil {
			t.Fatal(err)
		}
		if origin != host.OriginLocal {
			t.Fatalf("Resident origin: got %q, want %q", origin, host.OriginLocal)
		}
		routed, err := f.h.SlackThread(ctx, resID)
		if err != nil || routed {
			t.Fatalf("Resident SlackThread: got (%v, %v), want (false, nil)", routed, err)
		}
	})
}
