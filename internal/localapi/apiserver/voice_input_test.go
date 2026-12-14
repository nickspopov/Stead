package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// A voice input is owner text with Source.Via voice; its prior dialogue is
// never part of the history the API serves.
func TestVoiceInputRowIsCleanOwnerText(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "voice-row", "")
	const prior = "prior-dialogue-marker: not the report"
	body := `{"request_id":"voice-1","type":"input.submit","conversation_id":"` + conv + `","payload":{"text":"send the summary","mode":"follow_up","voice":{"context":"` + prior + `"}}}`
	if status, apiErr := post(t, d, body); status/100 != 2 {
		t.Fatalf("voice submit %d %+v", status, apiErr)
	}
	steer := strings.Replace(strings.Replace(body, "follow_up", "steer", 1), "voice-1", "voice-2", 1)
	if status, apiErr := post(t, d, steer); status != http.StatusBadRequest || apiErr.Code != localapi.CodeInvalidRequest {
		t.Fatalf("voice steer %d %+v", status, apiErr)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		page, err := d.client.HistoryAfter(ctx, conv, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) > 0 {
			row := page.Rows[0]
			if row.Kind != localapi.RowUser || row.Text == nil || row.Text.Text != "send the summary" || row.Source == nil || row.Source.Kind != "owner" || row.Source.Via != "voice" || row.Source.RequestID != "voice-1" {
				t.Fatalf("voice row %+v source %+v", row, row.Source)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input row not written")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, data := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/history?after=0&limit=10", "")
	if strings.Contains(string(data), "prior-dialogue-marker") || strings.Contains(string(data), "voice-input") {
		t.Fatalf("history exposes voice context: %s", data)
	}
	snapshot, err := d.client.Snapshot(ctx, conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	if encoded, _ := json.Marshal(snapshot); strings.Contains(string(encoded), "prior-dialogue-marker") {
		t.Fatalf("snapshot exposes voice context: %s", encoded)
	}
}
