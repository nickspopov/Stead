package slack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
)

func assertFilesInfoGET(t *testing.T, r *http.Request, fileID string) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/api/files.info" {
		t.Errorf("expected files.info GET, got %s %s", r.Method, r.URL.Path)
	}
	q := r.URL.Query()
	if len(q) != 1 || len(q["file"]) != 1 || q.Get("file") != fileID {
		t.Errorf("expected only encoded file ID in query, got %v", q)
	}
	if r.Header.Get("Authorization") != "Bearer test-bot-secret" {
		t.Error("missing bot authorization header")
	}
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 {
			t.Error("GET must have no body")
		}
	}
	if r.ContentLength != 0 {
		t.Error("GET must have zero content length")
	}
}

func TestFilesInfoGETEncodedQueryAndRateLimit(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	const id = "F+ &?=#123"
	calls := 0
	s.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		assertFilesInfoGET(t, r, id)
		res := response(429, `{"ok":false}`)
		res.Header.Set("Retry-After", "7")
		return res, nil
	})
	_, err := s.api(context.Background(), "files.info", s.cfg.BotToken, map[string]any{"file": id})
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "ratelimited" || ae.RetryAfter != 7 || ae.Unknown || calls != 1 {
		t.Fatalf("unexpected rate limit result: %v, calls=%d", err, calls)
	}
}

func TestFilesInfoInvalidArgumentsNeverDownloads(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "normal"
		if late {
			name = "late"
		}
		t.Run(name, func(t *testing.T) {
			s := newTestService(t, &testHandler{}, "https://slack.com/api/")
			ctx := context.Background()
			calls := 0
			s.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				assertFilesInfoGET(t, r, "F123")
				return response(200, `{"ok":false,"error":"invalid_arguments","file":{"id":"F123","url_private_download":"https://files.slack.com/private"}}`), nil
			})
			if late {
				e := inbound{Kind: "file_shared", EventID: "failed-share", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Files: []Attachment{{ID: "F123"}}}
				accept(t, s, e)
				q, err := s.ledger.next(ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.sharedFile(ctx, q); err != nil {
					t.Fatal(err)
				}
				if countState(t, s.ledger, "inbox", "failed") != 1 {
					t.Fatal("late metadata failure not recorded")
				}
			} else {
				a, err := s.download(ctx, Attachment{ID: "F123"})
				var ae *apiError
				if !errors.As(err, &ae) || ae.Code != "invalid_arguments" || ae.Unknown || a.Path != "" {
					t.Fatalf("unexpected metadata failure: %+v %v", a, err)
				}
			}
			if calls != 1 {
				t.Fatalf("unexpected download/retry: %d requests", calls)
			}
		})
	}
}

func TestOtherAPIMethodsRemainJSONPost(t *testing.T) {
	for _, method := range []string{"chat.postMessage", "apps.connections.open", "files.completeUploadExternal", "agents.sessions.setStatus"} {
		t.Run(method, func(t *testing.T) {
			s := newTestService(t, &testHandler{}, "https://slack.com/api/")
			calls := 0
			s.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/"+method || r.URL.RawQuery != "" {
					t.Error("non-files.info request changed")
				}
				if r.Header.Get("Authorization") != "Bearer test-bot-secret" || r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
					t.Error("POST headers changed")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if len(payload) != 1 || payload["file"] != "F123" {
					t.Fatalf("POST payload changed: %v", payload)
				}
				return response(200, `{"ok":true}`), nil
			})
			if _, err := s.api(context.Background(), method, s.cfg.BotToken, map[string]any{"file": "F123"}); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}
