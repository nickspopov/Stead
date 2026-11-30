package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/processes"
)

func TestProfileShellsListPersistentShellOfIdleRoot(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	idle := createLocal(t, d, "idle-root", "")
	h, err := d.host.Processes.Start(ctx, idle, "/bin/sleep 30", processes.Options{Persistent: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.host.Processes.Kill(context.Background(), idle, h.ID, 0) })
	// This test binary has no process monitor, so the shell may already have
	// failed; the running case is covered in processes.TestListAll*.
	list, err := d.client.ProfileShells(ctx)
	if err != nil || len(list.Shells) != 1 || list.Shells[0].ID != h.ID || list.Shells[0].ConversationID != idle || !list.Shells[0].Persistent {
		t.Fatalf("shells %+v %v", list, err)
	}
	work, err := d.client.ProfileWork(ctx)
	if err != nil || len(work.Trees) != 0 {
		t.Fatalf("work %+v %v", work, err)
	}
}

func TestAttachmentUploadAndWorkCommands(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "attach", "")
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypmp42\x00\x00\x00\x00mp42isom")...)
	// Video is a file like any other: staged, never inline.
	clip, err := d.client.StageAttachment(ctx, conv, "clip.mp4", "", mp4)
	if err != nil || clip.MIME != "video/mp4" || clip.Bytes != len(mp4) {
		t.Fatalf("mp4 %+v %v", clip, err)
	}
	if _, err = d.client.StageAttachment(ctx, conv, "big.png", "image/png", make([]byte, localapi.MaxAttachmentBytes+1)); apiCode(err) != localapi.CodeTooLarge {
		t.Fatalf("oversize: %v", err)
	}
	var buf bytes.Buffer
	if err = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	staged, err := d.client.StageAttachment(ctx, conv, "dot.png", "image/png", buf.Bytes())
	if err != nil || staged.MIME != "image/png" || staged.Bytes != buf.Len() {
		t.Fatalf("png %+v %v", staged, err)
	}
	// An image needs no text (spec §3.2): the empty-text check applies only without attachment_ids.
	payload, _ := json.Marshal(localapi.InputPayload{Text: "", Mode: localapi.ModeFollowUp, AttachmentIDs: []string{staged.ID}})
	accepted, err := d.client.Command(ctx, localapi.Command{RequestID: "img-in", Type: localapi.CommandInputSubmit, ConversationID: conv, Payload: payload})
	if err != nil || accepted.WorkID == "" {
		t.Fatalf("submit %+v %v", accepted, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		messages, err := d.host.Store.Messages(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) > 0 {
			if messages[0].Role != "user" || len(messages[0].Images) == 0 {
				t.Fatalf("owner row %+v", messages[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input row not written")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, err := d.client.CancelQueued(ctx, "qc", conv, []string{accepted.WorkID, "unknown"})
	if err != nil || r.Status != localapi.ReceiptSettled || !strings.Contains(r.Detail, `"unknown":"not_found"`) || strings.Contains(r.Detail, `"`+accepted.WorkID+`":"cancelled"`) {
		t.Fatalf("queue.cancel %+v %v", r, err)
	}
	if _, err = d.client.CancelAgent(ctx, "ac", conv, "no-such-child"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("agent.cancel unknown: %v", err)
	}
	snapshot, err := d.client.Snapshot(ctx, conv, 10)
	if err != nil || snapshot.Queue.Items == nil {
		t.Fatalf("snapshot queue %+v %v", snapshot.Queue, err)
	}
}

// The owner row of local input carries its admitting work and request ids, so
// a client links its pending bubble and the queue item to the row by id.
func TestOwnerRowCarriesWorkAndRequestID(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "ids", "")
	accepted, err := d.client.Submit(ctx, "req-ids", conv, "hello", localapi.ModeFollowUp)
	if err != nil || accepted.WorkID == "" {
		t.Fatalf("submit %+v %v", accepted, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		page, err := d.client.HistoryAfter(ctx, conv, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) > 0 {
			want := localapi.Source{Kind: "owner", Via: "local", WorkID: accepted.WorkID, RequestID: "req-ids"}
			if row := page.Rows[0]; row.Kind != localapi.RowUser || row.Source == nil || *row.Source != want {
				t.Fatalf("owner row %+v source %+v", row, row.Source)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("input row not written")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
