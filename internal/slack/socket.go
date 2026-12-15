package slack

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type apiError struct {
	Code       string
	RetryAfter int
	Unknown    bool
}

func (e *apiError) Error() string { return "Slack API: " + e.Code }
func safeAPIError(err error) string {
	var e *apiError
	if errors.As(err, &e) {
		return e.Code
	}
	return "transport_error"
}
func (s *Service) api(ctx context.Context, method, token string, payload any) (map[string]json.RawMessage, error) {
	// Delivery placement is independent of immutable conversation/status anchors.
	if fields, ok := payload.(map[string]any); ok && method != "agents.sessions.setStatus" {
		channel, _ := fields["channel"].(string)
		if channel == "" {
			channel, _ = fields["channel_id"].(string)
		}
		if strings.HasPrefix(channel, "D") {
			delete(fields, "thread_ts")
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	verb, endpoint := http.MethodPost, s.cfg.APIURL+method
	contentType := "application/json; charset=utf-8"
	var requestBody io.Reader = bytes.NewReader(body)
	if query, ok := payload.(url.Values); ok {
		// Read methods ignore JSON bodies; their arguments go in the query, never the token.
		endpoint += "?" + query.Encode()
		verb, requestBody = http.MethodGet, nil
	}
	if method == "files.getUploadURLExternal" {
		// Use the supported form encoding for this endpoint as a compatibility
		// alternative to JSON; other POST endpoints retain their JSON payloads.
		var params struct {
			Filename string `json:"filename"`
			Length   int64  `json:"length"`
		}
		if err := json.Unmarshal(body, &params); err != nil {
			return nil, err
		}
		requestBody = strings.NewReader(url.Values{
			"filename": {params.Filename},
			"length":   {strconv.FormatInt(params.Length, 10)},
		}.Encode())
		contentType = "application/x-www-form-urlencoded"
	}
	if method == "files.info" {
		// files.info documents GET; both incoming-file paths use this helper.
		// Only the file ID belongs in the query, never the authorization token.
		var params struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal(body, &params); err != nil {
			return nil, err
		}
		endpoint += "?" + url.Values{"file": {params.File}}.Encode()
		verb, requestBody = http.MethodGet, nil
	}
	req, err := http.NewRequestWithContext(ctx, verb, endpoint, requestBody)
	if err != nil {
		return nil, &apiError{Code: "invalid_api_url"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if verb == http.MethodPost {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, &apiError{Code: "network_error", Unknown: true}
	}
	defer res.Body.Close()
	if res.StatusCode == 429 {
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		if seconds < 1 {
			seconds = 1
		}
		return nil, &apiError{Code: "ratelimited", RetryAfter: seconds}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &apiError{Code: "http_" + strconv.Itoa(res.StatusCode), Unknown: res.StatusCode >= 500}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 2*1024*1024+1))
	if err != nil || len(data) > 2*1024*1024 {
		return nil, &apiError{Code: "invalid_response", Unknown: true}
	}
	var out map[string]json.RawMessage
	if err = json.Unmarshal(data, &out); err != nil {
		return nil, &apiError{Code: "invalid_json", Unknown: true}
	}
	var ok bool
	json.Unmarshal(out["ok"], &ok)
	if !ok {
		var code string
		json.Unmarshal(out["error"], &code)
		if code == "" {
			code = "missing_ok"
		}
		return nil, &apiError{Code: code, Unknown: code == "internal_error" || code == "fatal_error" || code == "request_timeout" || code == "service_unavailable"}
	}
	if warnings := out["response_metadata"]; len(warnings) > 0 {
		var metadata struct {
			Warnings []string `json:"warnings"`
		}
		if json.Unmarshal(warnings, &metadata) == nil && len(metadata.Warnings) > 0 {
			s.warning("Slack API returned warnings; review app/scopes and message limits")
		}
	}
	return out, nil
}
func (s *Service) deliver(ctx context.Context) error {
	last := map[string]time.Time{}
	for {
		d, err := s.ledger.outgoing(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			if err = wait(ctx, 100*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if delay := time.Until(last[d.Channel].Add(time.Second)); delay > 0 {
			if err = wait(ctx, delay); err != nil {
				return err
			}
		}
		send, err := s.ledger.beginSend(ctx, d.ID)
		if err != nil {
			return err
		}
		if !send {
			continue
		}
		payload := map[string]any{"channel": d.Channel, "unfurl_links": false, "unfurl_media": false, "client_msg_id": d.ID}
		if d.Thread != "" {
			payload["thread_ts"] = d.Thread
		}
		method := "chat.postMessage"
		if d.User != "" {
			method = "chat.postEphemeral"
			payload["user"] = d.User
			delete(payload, "client_msg_id")
		}
		if d.Markdown && d.User == "" {
			payload["markdown_text"] = d.Text
		} else {
			payload["text"] = d.Text
		}
		var result map[string]json.RawMessage
		var sendErr error
		var fileID string
		if d.FilePath != "" {
			fileID, sendErr = s.upload(ctx, d)
		} else if d.Operation == "react" {
			result, sendErr = s.residentReaction(ctx, d)
		} else if d.Operation != "post" && d.User == "" {
			result, sendErr = s.stream(ctx, d)
		} else {
			result, sendErr = s.api(ctx, method, s.cfg.BotToken, payload)
		}
		last[d.Channel] = time.Now()
		state, ts, why, after := "accepted", "", "", 0
		if sendErr != nil {
			why = safeAPIError(sendErr)
			state = "rejected"
			var ae *apiError
			if errors.As(sendErr, &ae) {
				if ae.Unknown {
					state = "unknown"
				}
				if ae.RetryAfter > 0 {
					state = "pending"
					after = ae.RetryAfter
				}
			}
		} else {
			ts = fileID
			if fileID == "" {
				json.Unmarshal(result["ts"], &ts)
			}
			if d.User != "" {
				json.Unmarshal(result["message_ts"], &ts)
			}
			if ts == "" {
				state = "unknown"
				why = "successful response lacked message timestamp"
			}
		}
		// A cancellation after the request still needs its ambiguous outcome recorded.
		writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = s.ledger.delivered(writeCtx, d.ID, state, ts, why, after)
		cancel()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}
func (s *Service) socketLoop(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		out, err := s.api(ctx, "apps.connections.open", s.cfg.AppToken, map[string]any{})
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && (ae.Code == "invalid_auth" || ae.Code == "not_authed" || ae.Code == "token_revoked" || ae.Code == "missing_scope") {
				return err
			}
			s.warning("Socket Mode open failed: " + safeAPIError(err))
		} else {
			var url string
			json.Unmarshal(out["url"], &url)
			conn, _, dialErr := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: s.client})
			if dialErr == nil {
				conn.SetReadLimit(1024 * 1024)
				s.setConnected(true)
				err = s.readSocket(ctx, conn)
				conn.CloseNow()
				s.setConnected(false)
				var durable *durabilityError
				if errors.As(err, &durable) {
					return err
				}
				backoff = time.Second
			} else {
				s.warning("Socket Mode connection failed")
			}
		}
		if err = wait(ctx, backoff); err != nil {
			return err
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

type durabilityError struct{ err error }

func (e *durabilityError) Error() string { return "Slack durable acceptance failed: " + e.err.Error() }
func (e *durabilityError) Unwrap() error { return e.err }
func (s *Service) readSocket(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var env struct {
			ID   string `json:"envelope_id"`
			Type string `json:"type"`
		}
		if err = json.Unmarshal(raw, &env); err != nil {
			return errors.New("invalid Socket Mode frame")
		}
		if env.Type == "disconnect" {
			return nil
		}
		if env.ID == "" {
			continue
		}
		event, err := s.normalize(raw)
		if err != nil {
			s.warning("ignored invalid or oversized Slack event")
			event = nil
		}
		if event != nil {
			resident, err := s.resident(ctx)
			if err == nil {
				_, err = s.ledger.accept(ctx, *event, resident)
			}
			if err != nil {
				return &durabilityError{err: err}
			}
		}
		// Only ledger I/O and the local Resident state read precede acknowledgement.
		// No model, HTTP enrichment or other handler calls.
		ack, _ := json.Marshal(map[string]string{"envelope_id": env.ID})
		ackCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err = conn.Write(ackCtx, websocket.MessageText, ack)
		cancel()
		if err != nil {
			return err
		}
	}
}
