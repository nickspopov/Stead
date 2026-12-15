package apiserver

import (
	"context"
	"errors"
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
