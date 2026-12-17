package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/voice"
)

// residentTurn starts a Resident run for one input at epoch and finishes it
// with final unless final is "-", leaving the run open for actions.
func residentTurn(t *testing.T, db *store.Store, id string, epoch int64, auto bool, key string, m store.Message, final string) (string, int64) {
	t.Helper()
	m.Role = "user"
	run, message, err := db.StartResidentRunMessage(context.Background(), id, m, key, epoch, auto)
	if err != nil {
		t.Fatal(err)
	}
	if final != "-" {
		if err = db.FinishRun(context.Background(), run, "completed", &store.Message{Role: "assistant", Text: final}); err != nil {
			t.Fatal(err)
		}
	}
	return run, message
}

func voicePreview(t *testing.T, d *daemon, id string) localapi.ResidentVoicePreview {
	t.Helper()
	preview, err := d.client.ResidentVoicePreview(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

// Input rows of channels, agents and jobs stay out; an explicit local message
// from such a run is in the local Chat and is included (D4). Quotes never
// reach voice.
func TestResidentVoiceInputIsTheLocalChatOnly(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := context.Background()
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := []input.File{{Name: "notes.txt", MIME: "text/plain", Bytes: 8, Path: "/private/staged/notes.txt"}}
	attached, _ := json.Marshal(files)
	owner := func(via string) store.Source { return store.Source{Kind: "owner", Via: via} }

	first, _ := residentTurn(t, db, id, 1, true, "local:1", store.Message{Text: "first question", Source: owner("local")}, "first answer")
	firstRun, err := db.ResidentRun(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	spoken := "spoken words"
	captioned := owner("voice")
	captioned.HostTextAt = len(spoken)
	residentTurn(t, db, id, 1, true, "local:2", store.Message{Text: spoken + input.FileLines(files), Files: attached, Source: captioned}, "read it")
	// A typed caption with an image and a file: only the caption is voice input.
	mixed := append([]input.File{{Name: "cat.png", MIME: "image/png", Bytes: 6, Path: "/private/staged/cat.png", Inline: true}}, files...)
	mixedFiles, _ := json.Marshal(mixed)
	caption := owner("local")
	caption.HostTextAt = len("see these")
	residentTurn(t, db, id, 1, true, "local:5", store.Message{Text: "see these" + input.FileLines(mixed), Images: json.RawMessage(`[{"mimeType":"image/png","data":"iVBORw0K"}]`), Files: mixedFiles, Source: caption}, "seen")
	residentTurn(t, db, id, 1, true, "local:3", store.Message{Text: input.FileLines(files), Files: attached, Source: owner("local")}, "saw the file")
	residentTurn(t, db, id, 1, true, "slack:l:1", store.Message{Text: "slack question", Source: store.Source{Kind: "owner", Via: "slack", Relation: "owner"}}, "slack answer")
	residentTurn(t, db, id, 1, true, "slack:l:2", store.Message{Text: "peer question", Source: store.Source{Kind: "channel", Via: "slack", Relation: "peer"}}, "peer answer")
	residentTurn(t, db, id, 1, true, "task:c1", store.Message{Text: "[channel inbox] mail text", Source: store.Source{Kind: "channel", Via: "inbox", Relation: "external"}}, "channel answer")
	residentTurn(t, db, id, 1, true, "task:a1", store.Message{Text: "agent message", Source: store.Source{Kind: "agent", Name: "peer"}}, "agent answer")
	residentTurn(t, db, id, 1, true, "task:j1", store.Message{Text: "job input", Source: store.Source{Kind: "job", Name: "pulse"}}, "job answer")
	job, _ := residentTurn(t, db, id, 1, true, "task:j2", store.Message{Text: "second job input", Source: store.Source{Kind: "job", Name: "pulse"}}, "-")
	if _, _, err = db.RecordResidentAction(ctx, store.ResidentAction{ID: "job-note", RunID: job, Kind: "message", Text: "note from a job run"}); err != nil {
		t.Fatal(err)
	}
	if err = db.FinishRun(ctx, job, "completed", &store.Message{Role: "assistant", Text: "job final"}); err != nil {
		t.Fatal(err)
	}
	// A reply to an agent message reaches voice as the owner's words only.
	replying := owner("local")
	replying.ReplyTo = "f:" + strconv.FormatInt(firstRun.FinalMessageID, 10)
	run, manual := residentTurn(t, db, id, 1, false, "local:4", store.Message{Text: "manual question", Source: replying}, "-")
	for _, action := range []store.ResidentAction{
		{ID: "react", RunID: run, Kind: "reaction", Text: "eyes", TargetMessageID: manual},
		{ID: "msg", RunID: run, Kind: "message", Text: "explicit reply", TargetMessageID: manual},
	} {
		if _, _, err = db.RecordResidentAction(ctx, action); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.FinishRun(ctx, run, "completed", &store.Message{Role: "assistant", Text: "unsent draft"}); err != nil {
		t.Fatal(err)
	}

	preview := voicePreview(t, d, id)
	want := []localapi.VoiceTurn{{Role: "user", Text: "first question"}, {Role: "assistant", Text: "first answer"}, {Role: "user", Text: spoken},
		{Role: "assistant", Text: "read it"}, {Role: "user", Text: "see these"}, {Role: "assistant", Text: "seen"}, {Role: "assistant", Text: "saw the file"}, {Role: "assistant", Text: "note from a job run"}, {Role: "user", Text: "manual question"}, {Role: "assistant", Text: "explicit reply"}}
	got, _ := json.Marshal(preview.Input)
	wanted, _ := json.Marshal(want)
	size := 0
	for _, turn := range want {
		size += len(turn.Text)
	}
	if string(got) != string(wanted) || preview.Messages != len(want) || preview.Bytes != size {
		t.Fatalf("preview %s (%d messages, %d bytes)\nwant %s", got, preview.Messages, preview.Bytes, wanted)
	}

	answer, err := d.client.VoiceSession(ctx, id, "v=0 offer", 1)
	if err != nil || answer != "v=0 answer" {
		t.Fatalf("session %q %v", answer, err)
	}
	sent, _ := json.Marshal(f.input)
	if string(sent) != string(got) {
		t.Fatalf("session input %s, preview %s", sent, got)
	}
	view, err := d.client.ResidentSettings(ctx)
	if err != nil || f.instructions != view.VoiceCallInstructions || strings.Contains(f.instructions, "first question") {
		t.Fatalf("instructions %q, view %q %v", f.instructions, view.VoiceCallInstructions, err)
	}

	ordinary := createLocal(t, d, "voice-preview-ordinary", "")
	if _, err = d.client.ResidentVoicePreview(ctx, ordinary); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("ordinary preview: %v", err)
	}
}

func TestResidentVoiceInputLimits(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 70 {
		residentTurn(t, db, id, 1, true, "local:q"+string(rune('a'+i/26))+string(rune('a'+i%26)), store.Message{Text: "q", Source: store.Source{Kind: "owner", Via: "local"}}, "a")
	}
	preview := voicePreview(t, d, id)
	if preview.Messages != residentVoiceMessages || preview.Bytes != residentVoiceMessages || preview.Input[0].Role != "user" {
		t.Fatalf("message cap: %d messages, %d bytes, first %+v", preview.Messages, preview.Bytes, preview.Input[0])
	}
	// Each long text is cut at a rune boundary; whole items fill the byte budget.
	long := strings.Repeat("\u20ac", 2000)
	for i := range 4 {
		residentTurn(t, db, id, 1, true, "local:long"+string(rune('a'+i)), store.Message{Text: "short", Source: store.Source{Kind: "owner", Via: "local"}}, long)
	}
	preview = voicePreview(t, d, id)
	cut := strings.Repeat("\u20ac", (residentVoiceTurnBytes-len("…"))/3) + "…"
	if preview.Messages != 6 || preview.Input[1].Text != cut || preview.Input[0].Text != "short" || preview.Bytes != 3*len(cut)+3*len("short") {
		t.Fatalf("byte cap: %d messages, %d bytes, %+v", preview.Messages, preview.Bytes, preview.Input[0])
	}
	if len(cut) > residentVoiceTurnBytes {
		t.Fatalf("cut text is %d bytes", len(cut))
	}
}

func TestResidentVoiceSessionFollowsTheEpoch(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := context.Background()
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	residentTurn(t, db, id, 1, true, "local:1", store.Message{Text: "private question", Source: store.Source{Kind: "owner", Via: "local"}}, "private answer")
	frames := []localapi.VoiceFrame{{Speaker: "owner", EndMS: 100, Text: "hi"}}
	refused := func(stage string, epoch int64) {
		t.Helper()
		if _, err := d.client.VoiceSession(ctx, id, "v=0 offer", epoch); apiCode(err) != localapi.CodeReadOnly {
			t.Fatalf("%s session at %d: %v", stage, epoch, err)
		}
		if _, err := d.client.AppendVoice(ctx, id, "call-"+stage, 0, frames, epoch); apiCode(err) != localapi.CodeReadOnly {
			t.Fatalf("%s append at %d: %v", stage, epoch, err)
		}
		if epoch == 0 {
			return
		}
		payload, _ := json.Marshal(localapi.InputPayload{Text: "do it", Mode: localapi.ModeFollowUp, Voice: &localapi.VoiceInput{}, ResidentEpoch: epoch})
		if _, err := d.client.Command(ctx, localapi.Command{RequestID: "voice-" + stage, Type: localapi.CommandInputSubmit, ConversationID: id, Payload: payload}); apiCode(err) != localapi.CodeReadOnly {
			t.Fatalf("%s delegation at %d: %v", stage, epoch, err)
		}
	}
	refused("on-0", 0)
	refused("on-2", 2)
	if _, err = d.client.AppendVoice(ctx, id, "call", 0, frames, 1); err != nil {
		t.Fatalf("append at the epoch: %v", err)
	}
	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	refused("stopping", 1)
	if err = d.host.Engine.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	refused("off", 1)
	if preview := voicePreview(t, d, id); preview.Messages != 2 {
		t.Fatalf("Off preview %+v", preview)
	}
	if err = d.host.Engine.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	refused("old", 1)
	if len(f.calls) != 0 {
		t.Fatalf("refused sessions reached the provider: %v", f.calls)
	}
	if _, err = d.client.VoiceSession(ctx, id, "v=0 offer", 2); err != nil || len(f.calls) != 1 {
		t.Fatalf("session at the new epoch: %v %v", err, f.calls)
	}

	ordinary := createLocal(t, d, "voice-append-ordinary", "")
	if _, err = d.client.AppendVoice(ctx, ordinary, "call", 0, frames, 2); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("ordinary append with an epoch: %v", err)
	}

	f.fail = &voice.LiveError{Message: "OpenAI refused the voice session: HTTP 400", Status: http.StatusBadRequest}
	if _, err = d.client.VoiceSession(ctx, id, "v=0 offer", 2); apiCode(err) != localapi.CodeUnavailable || !strings.Contains(err.Error(), "may exceed its limit") {
		t.Fatalf("refused Resident session: %v", err)
	}
}

func TestResidentVoiceSessionStopCancelsTheProviderRequest(t *testing.T) {
	d := startDaemon(t)
	f := stubVoice(t)
	ctx := context.Background()
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entered, cancelled := make(chan struct{}), make(chan error, 1)
	f.during = func(ctx context.Context) (string, error) {
		close(entered)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return "", &voice.LiveError{Message: "could not reach OpenAI", Retryable: true}
	}
	result := make(chan error, 1)
	go func() {
		_, err := d.client.VoiceSession(ctx, id, "v=0 offer", 1)
		result <- err
	}()
	<-entered
	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = <-cancelled; err == nil {
		t.Fatal("the provider request was not cancelled")
	}
	if err = <-result; apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("stopped session: %v", err)
	}

	// An answer that arrives after an Off and On cycle is dropped.
	if err = d.host.Engine.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = d.host.Engine.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	f.during = func(context.Context) (string, error) {
		for _, step := range []func() error{
			func() error { return d.host.Engine.BeginResidentStop(ctx, id, 2) },
			func() error { return d.host.Engine.FinishResidentStop(ctx, id, 2) },
			func() error { return d.host.Engine.StartResident(ctx, id, 2) },
		} {
			if err := step(); err != nil {
				return "", err
			}
		}
		return "v=0 answer", nil
	}
	if answer, err := d.client.VoiceSession(ctx, id, "v=0 offer", 2); apiCode(err) != localapi.CodeReadOnly || answer != "" {
		t.Fatalf("answer across a cycle: %q %v", answer, err)
	}
}
