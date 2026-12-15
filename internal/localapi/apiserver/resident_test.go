package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

func TestResidentLookupAndEpochBoundSubmit(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if _, ok, err := d.client.Resident(ctx); ok || err != nil {
		t.Fatalf("no Resident: ok=%t err=%v", ok, err)
	}
	ordinary, err := d.client.CreateConversation(ctx, "c-1", localapi.CreateConversationPayload{Name: "ordinary"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resident, ok, err := d.client.Resident(ctx)
	if err != nil || !ok || resident != (localapi.Resident{ID: id, Mode: "on", Epoch: 1}) {
		t.Fatalf("On: %+v %t %v", resident, ok, err)
	}
	refused := func(request string, target localapi.Resident) {
		t.Helper()
		if _, err := d.client.SubmitResident(ctx, request, target, "hello"); apiCode(err) != localapi.CodeReadOnly {
			t.Fatalf("%s: %v", request, err)
		}
		var apiErr *localclient.Error
		if _, err := d.client.Receipt(ctx, request); !errors.As(err, &apiErr) || apiErr.Status != 404 {
			t.Fatalf("%s left a receipt: %v", request, err)
		}
	}
	refused("wrong-epoch", localapi.Resident{ID: id, Epoch: 2})
	refused("ordinary-target", localapi.Resident{ID: ordinary.ConversationID, Epoch: 1})
	if receipt, err := d.client.Submit(ctx, "plain", ordinary.ConversationID, "hello", localapi.ModeFollowUp); err != nil || receipt.Status != localapi.ReceiptAccepted {
		t.Fatalf("ordinary submit: %+v %v", receipt, err)
	}
	first, err := d.client.SubmitResident(ctx, "r-1", resident, "hello")
	if err != nil || first.Status != localapi.ReceiptAccepted || first.ConversationID != id || first.Mode != localapi.ModeFollowUp || first.Duplicate {
		t.Fatalf("On submit: %+v %v", first, err)
	}
	if again, err := d.client.SubmitResident(ctx, "r-1", resident, "hello"); err != nil || !again.Duplicate || again.WorkID != first.WorkID {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if _, err = d.client.Submit(ctx, "r-1", id, "hello", localapi.ModeFollowUp); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("same request without epoch: %v", err)
	}

	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = d.host.Engine.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if off, _, err := d.client.Resident(ctx); err != nil || off.Mode != "off" || off.Epoch != 1 {
		t.Fatalf("Off: %+v %v", off, err)
	}
	refused("while-off", resident)
	if err = d.host.Engine.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	refused("stale-after-on", resident)
	resident.Epoch = 2
	if receipt, err := d.client.SubmitResident(ctx, "r-2", resident, "hello"); err != nil || receipt.Status != localapi.ReceiptAccepted {
		t.Fatalf("new epoch: %+v %v", receipt, err)
	}
}

func residentMode(t *testing.T, d *daemon, body string) (int, localapi.Resident, localapi.Error) {
	t.Helper()
	status, data := raw(t, d, http.MethodPost, "/v1/profiles/default/resident/mode", body)
	var resident localapi.Resident
	var apiErr localapi.Error
	if status == http.StatusOK {
		if err := json.Unmarshal(data, &resident); err != nil {
			t.Fatal(err)
		}
	} else {
		json.Unmarshal(data, &apiErr)
	}
	return status, resident, apiErr
}

// nextResidentChange skips other events, failing on any that would show the
// Resident doing work.
func nextResidentChange(t *testing.T, events *bufio.Reader) localapi.ResidentChangedPayload {
	t.Helper()
	for {
		event := nextEvent(t, events)
		switch event.Kind {
		case localapi.EventResidentChanged:
			var p localapi.ResidentChangedPayload
			if err := json.Unmarshal(event.Payload, &p); err != nil {
				t.Fatal(err)
			}
			return p
		case localapi.EventRunStarted, localapi.EventMessageAppended, localapi.EventToolStarted:
			t.Fatalf("the Resident worked: %+v", event)
		}
	}
}

func TestResidentModeRouteAndChangedEvents(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if status, _, apiErr := residentMode(t, d, `{"id":"x","epoch":1,"mode":"off","confirm":true}`); status != http.StatusNotFound || apiErr.Details["reason"] != localapi.ReasonNoResident {
		t.Fatalf("no Resident: %d %+v", status, apiErr)
	}
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events := rawEvents(t, d.socket, "?conversation_id="+id)
	for line := ""; line != ": connected\n"; {
		if line, err = events.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}

	for name, body := range map[string]string{
		"unconfirmed":   `{"id":"` + id + `","epoch":1,"mode":"off"}`,
		"unknown mode":  `{"id":"` + id + `","epoch":1,"mode":"paused","confirm":true}`,
		"no id":         `{"epoch":1,"mode":"off","confirm":true}`,
		"no epoch":      `{"id":"` + id + `","mode":"off","confirm":true}`,
		"unknown field": `{"id":"` + id + `","epoch":1,"mode":"off","confirm":true,"force":true}`,
	} {
		if status, _, apiErr := residentMode(t, d, body); status != http.StatusBadRequest || apiErr.Code != localapi.CodeInvalidRequest {
			t.Fatalf("%s: %d %+v", name, status, apiErr)
		}
	}
	for name, body := range map[string]string{
		"stale epoch": `{"id":"` + id + `","epoch":2,"mode":"off","confirm":true}`,
		"on while on": `{"id":"` + id + `","epoch":1,"mode":"on","confirm":true}`,
		"other id":    `{"id":"other","epoch":1,"mode":"off","confirm":true}`,
	} {
		if status, _, apiErr := residentMode(t, d, body); status != http.StatusConflict || apiErr.Code != localapi.CodeStaleTarget || apiErr.Details["mode"] != "on" || apiErr.Details["epoch"] != "1" {
			t.Fatalf("%s: %d %+v", name, status, apiErr)
		}
	}
	if status, _ := raw(t, d, http.MethodPost, "/v1/profiles/other/resident/mode", `{"id":"`+id+`","epoch":1,"mode":"off","confirm":true}`); status != http.StatusNotFound {
		t.Fatalf("other profile: %d", status)
	}

	// A Stopping Resident still takes an explicit stop; Off again retries the drain.
	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if change := nextResidentChange(t, events); change != (localapi.ResidentChangedPayload{Mode: "stopping", Epoch: 1}) {
		t.Fatalf("stopping: %+v", change)
	}
	if receipt, err := d.client.Stop(ctx, "stop-stopping", id, ""); err != nil || receipt.Status != localapi.ReceiptSettled {
		t.Fatalf("stop while Stopping: %+v %v", receipt, err)
	}
	status, resident, apiErr := residentMode(t, d, `{"id":"`+id+`","epoch":1,"mode":"off","confirm":true}`)
	if status != http.StatusOK || resident.ID != id || resident.Epoch != 1 || (resident.Mode != "stopping" && resident.Mode != "off") {
		t.Fatalf("off retry: %d %+v %+v", status, resident, apiErr)
	}
	if change := nextResidentChange(t, events); change != (localapi.ResidentChangedPayload{Mode: "off", Epoch: 1}) {
		t.Fatalf("drained: %+v", change)
	}
	if off, ok, err := d.client.Resident(ctx); err != nil || !ok || off != (localapi.Resident{ID: id, Mode: "off", Epoch: 1}) {
		t.Fatalf("GET after drain: %+v %t %v", off, ok, err)
	}
	if _, err = d.client.Stop(ctx, "stop-off", id, ""); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("stop while Off: %v", err)
	}
	if _, err = d.client.SubmitResident(ctx, "while-off", localapi.Resident{ID: id, Epoch: 1}, "hello"); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("submit while Off: %v", err)
	}

	status, resident, apiErr = residentMode(t, d, `{"id":"`+id+`","epoch":1,"mode":"on","confirm":true}`)
	if status != http.StatusOK || resident != (localapi.Resident{ID: id, Mode: "on", Epoch: 2}) {
		t.Fatalf("on: %d %+v %+v", status, resident, apiErr)
	}
	if change := nextResidentChange(t, events); change != (localapi.ResidentChangedPayload{Mode: "on", Epoch: 2}) {
		t.Fatalf("on event: %+v", change)
	}
	if status, _, apiErr = residentMode(t, d, `{"id":"`+id+`","epoch":1,"mode":"off","confirm":true}`); status != http.StatusConflict || apiErr.Details["epoch"] != "2" {
		t.Fatalf("off at the previous epoch: %d %+v", status, apiErr)
	}
	history, err := d.client.History(ctx, id, 0, 50)
	if err != nil || len(history.Rows) != 0 {
		t.Fatalf("Off and On wrote history: %+v %v", history, err)
	}
}
