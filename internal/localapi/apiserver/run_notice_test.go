package apiserver

import (
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
)

func TestRunFinishedFrameCarriesNotice(t *testing.T) {
	for _, c := range []struct {
		event engine.Event
		want  string
	}{
		{engine.Event{Kind: engine.EventRunFinished, RunID: "r", Status: "completed", Notice: engine.NoticeReply}, `"payload":{"run_id":"r","status":"completed","notice":"reply"}`},
		{engine.Event{Kind: engine.EventRunStarted, RunID: "r", Status: "running"}, `"payload":{"run_id":"r","status":"running"}`},
	} {
		frame, err := eventFrame(c.event, "default", "i:1")
		if err != nil || !strings.Contains(frame, c.want) {
			t.Fatalf("frame %s %v, want %s", frame, err, c.want)
		}
	}
}
