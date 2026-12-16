package apiserver

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/voice"
)

// Limits of the conversation a Resident voice call starts with. They stay well
// below OpenAI's default of 8,192 rendered tokens; an overflow refuses the session.
const (
	residentVoiceMessages  = 128
	residentVoiceBytes     = 16000
	residentVoiceTurnBytes = 4000
	residentVoiceScan      = 2000 // Chat positions read at most, newest first
	residentVoicePage      = 100
)

const residentVoiceRefused = "OpenAI refused the voice session: the starting transcript or instructions may exceed its limit; see the preview in Resident settings"

// residentVoiceSession starts a call of the Resident only while it is On at
// req.Epoch: checked before the history is read, at admission right before
// the provider request (a stop that begins later cancels that request), and
// again before the answer is returned.
func (s *server) residentVoiceSession(w http.ResponseWriter, ctx context.Context, id string, req localapi.VoiceSessionRequest) error {
	state, err := s.Engine.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Mode != store.ResidentOn || state.Epoch != req.Epoch {
		return residentVoiceOff()
	}
	input, _, err := residentVoiceInput(ctx, s.Engine.Store, id)
	if err != nil {
		return err
	}
	instructions := s.Engine.ResidentVoiceInstructions(state.Settings.VoiceInstructions)
	name, err := s.voiceChoice(ctx)
	if err != nil {
		return err
	}
	admitted, release, err := s.Engine.AdmitResidentVoice(ctx, id, req.Epoch)
	if err != nil {
		return residentVoiceAdmission(err)
	}
	answer, err := liveSession(admitted, s.VoiceRoot, name, instructions, input, req.SDP)
	release()
	if checkErr := s.Engine.RequireResidentEpoch(ctx, id, req.Epoch); checkErr != nil {
		return residentVoiceAdmission(checkErr)
	}
	var live *voice.LiveError
	if errors.As(err, &live) && live.Status == http.StatusBadRequest {
		err = &voice.LiveError{Message: residentVoiceRefused}
	}
	return writeAnswer(w, answer, err)
}

func residentVoiceOff() error {
	return apiError(http.StatusForbidden, localapi.CodeReadOnly, "the Resident is not On at this epoch")
}

func residentVoiceAdmission(err error) error {
	if errors.Is(err, engine.ErrResidentOff) {
		return residentVoiceOff()
	}
	return err
}

// residentVoicePreview is the conversation a Resident voice call started now
// would begin with; any mode, read only.
func (s *server) residentVoicePreview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	if resident, err := s.Engine.Store.IsResident(ctx, id); err != nil {
		return err
	} else if !resident {
		e := notFound("Resident conversation")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNotResident}
		return e
	}
	input, size, err := residentVoiceInput(ctx, s.Engine.Store, id)
	if err != nil {
		return err
	}
	preview := localapi.ResidentVoicePreview{Input: make([]localapi.VoiceTurn, len(input)), Messages: len(input), Bytes: size}
	for i, turn := range input {
		preview.Input[i] = localapi.VoiceTurn(turn)
	}
	return writeJSON(w, http.StatusOK, preview)
}

// residentVoiceInput selects, newest first, whole Chat items of the local
// audience: the owner's inputs typed or spoken here (without lines the host
// appended; attachment-only inputs skipped), finals selected for them and
// explicit local messages. Reactions, Slack and channel items, Activity and
// every other row stay out. It returns them oldest first with the total
// bytes of their text.
func residentVoiceInput(ctx context.Context, st *store.Store, id string) ([]voice.Turn, int, error) {
	var newest []voice.Turn
	size := 0
	var cursor store.ResidentChatCursor
	for scanned := 0; scanned < residentVoiceScan; scanned += residentVoicePage {
		entries, next, more, err := st.ResidentChat(ctx, id, cursor, residentVoicePage)
		if err != nil {
			return nil, 0, err
		}
		for i := len(entries) - 1; i >= 0; i-- {
			turn, ok := residentVoiceTurn(entries[i])
			if !ok {
				continue
			}
			if len(newest) == residentVoiceMessages || size+len(turn.Text) > residentVoiceBytes {
				slices.Reverse(newest)
				return newest, size, nil
			}
			newest = append(newest, turn)
			size += len(turn.Text)
		}
		if !more {
			break
		}
		cursor = next
	}
	slices.Reverse(newest)
	return newest, size, nil
}

func residentVoiceTurn(e store.ResidentChatEntry) (voice.Turn, bool) {
	if e.Audience != localapi.AudienceLocal {
		return voice.Turn{}, false
	}
	role := "assistant"
	switch e.Kind {
	case localapi.ChatInput:
		if e.Source == nil || e.Source.Kind != "owner" || (e.Source.Via != "local" && e.Source.Via != "voice") || (e.Attached && e.Source.HostTextAt == 0) {
			return voice.Turn{}, false
		}
		role = "user"
	case localapi.ChatFinal, localapi.ChatMessage:
	default:
		return voice.Turn{}, false
	}
	text := strings.TrimSpace(e.Text)
	if text == "" {
		return voice.Turn{}, false
	}
	if len(text) > residentVoiceTurnBytes {
		cut := residentVoiceTurnBytes - len("…")
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	return voice.Turn{Role: role, Text: text}, true
}
