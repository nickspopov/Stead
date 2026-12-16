package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"
)

const (
	LiveModel    = "gpt-live-1.1"
	DefaultVoice = "marin"
)

// Voices are the built-in GPT-Live voices.
var Voices = []string{
	"alloy", "ash", "ballad", "beacon", "bossa", "brise", "calandria", "cedar", "cinder", "compas",
	"coral", "delta", "destello", "echo", "flitz", "gleam", "halo", "harema", "hornero", "juni",
	"luciernaga", "marin", "meridian", "nira", "noeul", "nuri", "pearl", "quartz", "ripple", "sage",
	"shida", "shimmer", "sillage", "stone", "tempo", "verse", "vesper", "willow",
}

func KnownVoice(name string) bool { return slices.Contains(Voices, name) }

// ValidKey reports whether SetKey accepts key, without storing it.
func ValidKey(key string) bool { return keyPattern.MatchString(key) }

// LiveError is a failure whose Message is safe to show: it never carries the
// key, a provider response body or transport details.
type LiveError struct {
	Message   string
	Retryable bool
	// Status is the HTTP status of OpenAI's refusal, 0 for other failures.
	Status int
}

func (e *LiveError) Error() string { return e.Message }

// Replaced in tests.
var (
	liveKey      = readKey
	liveEndpoint = "https://api.openai.com/v1/live/sessions"
	liveHTTP     = &http.Client{
		Timeout: 30 * time.Second,
		// A redirect would carry the key elsewhere; the answer must come from the endpoint itself.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// Turn is one message of the conversation a session starts with.
type Turn struct {
	Role string `json:"role"` // user or assistant
	Text string `json:"text"`
}

// Session starts a GPT-Live session with client delegation and returns the
// SDP answer to the WebRTC offer sdp. A session with input starts with those
// turns as its conversation.
func Session(ctx context.Context, root, voice, instructions string, input []Turn, sdp string) (string, error) {
	session := map[string]any{
		"model":        LiveModel,
		"instructions": instructions,
		"audio":        map[string]any{"output": map[string]string{"voice": voice}},
		"delegation":   map[string]string{"type": "client"},
		"client": map[string]any{"data_channel": map[string]any{
			"allowed_client_events": []string{"session.close", "session.commentary.append", "session.thinking.append"},
		}},
	}
	if len(input) > 0 {
		items := make([]map[string]any, len(input))
		for i, turn := range input {
			kind := "input_text"
			if turn.Role == "assistant" {
				kind = "output_text"
			}
			items[i] = map[string]any{"type": "message", "role": turn.Role, "content": []map[string]string{{"type": kind, "text": turn.Text}}}
		}
		session["input"] = items
	}
	return startLive(ctx, root, sdp, session)
}

const (
	previewInstructions = "You are demonstrating your voice to the owner of a personal agent. Say one short, friendly greeting in English, then stop. Do not ask questions, do not offer help and do not delegate."
	previewGreeting     = "Greet the owner now in one short sentence."
)

// Preview starts a GPT-Live session in which the model speaks one
// short greeting in voice. The page's data channel may only close the session
// and only hears that it started, closed or failed.
func Preview(ctx context.Context, root, voice, sdp string) (string, error) {
	return startLive(ctx, root, sdp, map[string]any{
		"model":        LiveModel,
		"instructions": previewInstructions,
		"audio":        map[string]any{"output": map[string]string{"voice": voice}},
		"input": []map[string]any{{
			"type": "message", "role": "developer",
			"content": []map[string]string{{"type": "input_text", "text": previewGreeting}},
		}},
		"client": map[string]any{"data_channel": map[string]any{
			"allowed_client_events": []string{"session.close"},
			"allowed_server_events": []map[string]string{{"type": "session.started"}, {"type": "session.closed"}, {"type": "error"}},
		}},
	})
}

func startLive(ctx context.Context, root, sdp string, session map[string]any) (string, error) {
	key, err := liveKey(ctx, root)
	if errors.Is(err, errNoKey) {
		return "", &LiveError{Message: "voice is not configured: no OpenAI API key is set"}
	}
	if err != nil {
		return "", &LiveError{Message: "the OpenAI API key for voice could not be read"}
	}
	body, err := json.Marshal(map[string]any{"session": session, "transport": map[string]string{"type": "webrtc", "sdp": sdp}})
	if err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, liveEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	response, err := liveHTTP.Do(request)
	if err != nil {
		return "", &LiveError{Message: "could not reach OpenAI", Retryable: true}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK {
		return "", &LiveError{Message: fmt.Sprintf("OpenAI refused the voice session: HTTP %d", response.StatusCode), Retryable: response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests, Status: response.StatusCode}
	}
	var created struct {
		Transport struct {
			SDP string `json:"sdp"`
		} `json:"transport"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil || created.Transport.SDP == "" {
		return "", &LiveError{Message: "OpenAI answered without an SDP answer"}
	}
	return created.Transport.SDP, nil
}
