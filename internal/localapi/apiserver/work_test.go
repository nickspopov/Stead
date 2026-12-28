package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// waitingProvider answers only when its run is cancelled.
type waitingProvider struct{ asked chan struct{} }

func (p waitingProvider) Complete(ctx context.Context, _ provider.Request) (provider.Result, error) {
	p.asked <- struct{}{}
	<-ctx.Done()
	return provider.Result{}, ctx.Err()
}

// The profile-wide Now reads hold running shells only and the active or
// recently finished subagents; the conversation reads keep the full history.
func TestProfileNowReads(t *testing.T) {
	model := waitingProvider{make(chan struct{}, 1)}
	d := startDaemonWithProvider(t, model)
	ctx := context.Background()
	root := createLocal(t, d, "now-root", "")
	done, err := d.host.Processes.Start(ctx, root, "printf done", processes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if done, err = d.host.Processes.Await(ctx, root, done.ID, 10*time.Second); err != nil || done.Running {
		t.Fatalf("done shell %+v %v", done, err)
	}
	child, err := d.host.Tasks.Spawn(ctx, root, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	<-model.asked
	work, err := d.client.ProfileWork(ctx)
	if err != nil || len(work.Trees) != 1 || work.Trees[0].RootID != root || len(work.Trees[0].Agents) != 1 || work.Trees[0].Agents[0].FinishedAt != nil {
		t.Fatalf("pending child %+v %v", work, err)
	}
	events, _ := d.hub.Subscribe(0, 0)
	defer events.Close()
	if err = d.host.Tasks.Cancel(ctx, root, child.ID); err != nil {
		t.Fatal(err)
	}
	// The host says when the run has stopped; the end can be read then.
	timeout := time.After(10 * time.Second)
	for stopped := false; !stopped; {
		select {
		case event := <-events.Events():
			stopped = event.Kind == localapi.EventSnapshotInvalidate && event.ConversationID == root && slices.Contains(event.Sections, "work")
		case <-timeout:
			t.Fatal("no event after the end of a cancelled child")
		}
	}
	work, err = d.client.ProfileWork(ctx)
	if err != nil || len(work.Trees) != 1 || work.Trees[0].Agents[0].Status != "cancelled" || work.Trees[0].Agents[0].FinishedAt == nil {
		t.Fatalf("cancelled child %+v %v", work, err)
	}
	tree, err := d.client.Work(ctx, root)
	if err != nil || len(tree.Agents) != 1 || tree.Agents[0].FinishedAt != nil {
		t.Fatalf("conversation work %+v %v", tree, err)
	}
	list, err := d.client.ProfileShells(ctx)
	if err != nil || len(list.Shells) != 0 {
		t.Fatalf("profile shells must hold running shells only: %+v %v", list, err)
	}
	if list, err = d.client.Shells(ctx, root); err != nil || len(list.Shells) != 1 || list.Shells[0].ID != done.ID {
		t.Fatalf("conversation shells %+v %v", list, err)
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

// Only an item whose recorded source proves an owner message is marked, and
// nothing else of the source leaves the host.
func TestQueueItemsMarkOwnerMessages(t *testing.T) {
	d := startDaemon(t)
	ctx := t.Context()
	if err := d.host.Engine.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	ordinary := createLocal(t, d, "queue-owner", "")
	resident, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Without workers everything admitted stays queued.
	if err = d.host.Tasks.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, id string
		epoch    int64
	}{{"ordinary", ordinary, 0}, {"resident", resident, 1}} {
		t.Run(c.name, func(t *testing.T) {
			staged, err := d.client.StageAttachment(ctx, c.id, "notes.txt", "text/plain", []byte("notes"))
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]bool{}
			for name, payload := range map[string]localapi.InputPayload{
				"text":  {Text: "hello"},
				"files": {AttachmentIDs: []string{staged.ID}},
				"goal":  {Text: "ship it", Goal: &localapi.InputGoal{}},
			} {
				payload.Mode, payload.ResidentEpoch = localapi.ModeFollowUp, c.epoch
				data, _ := json.Marshal(payload)
				r, err := d.client.Command(ctx, localapi.Command{RequestID: c.name + "-" + name, Type: localapi.CommandInputSubmit, ConversationID: c.id, Payload: data})
				if err != nil {
					t.Fatal(name, err)
				}
				want[r.WorkID] = true
			}
			for name, source := range map[string]store.Source{
				"voice":           {Kind: "owner", Via: "voice"},
				"slack-owner":     {Kind: "owner", Via: "slack", Relation: "owner"},
				"slack-unchecked": {Kind: "owner", Via: "slack"},
				"owner-event":     {Kind: "owner", Via: "slack", Relation: "owner", Event: "attachment-update"},
				"legacy":          {},
				"watch":           {Kind: "job", ID: "j1", Name: "private-name", JobKind: "watch"},
				"watch-change":    {Kind: "host", Event: "watch", JobKind: "watch"},
				"bash-done":       {Kind: "host", Event: "bash-done"},
				"parent":          {Kind: "agent", ID: "a1", Name: "private-name", Relation: "parent"},
				"peer":            {Kind: "agent", ID: "a1", Name: "private-name", Relation: "peer"},
				"completion":      {Kind: "subagent", ID: "a1", Name: "private-name", Status: "completed"},
				"channel":         {Kind: "channel", Via: "mail", Name: "private-name", Relation: "peer"},
			} {
				a, err := d.host.Tasks.EnqueueWithMode(ctx, c.id, name, "", localapi.ModeFollowUp, source)
				if err != nil {
					t.Fatal(name, err)
				}
				want[a.ID] = name == "voice" || name == "slack-owner"
			}
			status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+c.id+"/snapshot", "")
			var snapshot struct {
				Queue struct {
					Pending int              `json:"pending"`
					Items   []map[string]any `json:"items"`
				} `json:"queue"`
			}
			if err = json.Unmarshal(body, &snapshot); err != nil || status != http.StatusOK || snapshot.Queue.Pending != len(want) || len(snapshot.Queue.Items) != len(want) {
				t.Fatalf("%d %s %v", status, body, err)
			}
			for _, item := range snapshot.Queue.Items {
				owner, present := item["owner"]
				if marked := want[item["work_id"].(string)]; present != marked || (marked && owner != true) {
					t.Errorf("owner %v, want %t: %v", owner, marked, item)
				}
			}
			if strings.Contains(string(body), "private-name") {
				t.Errorf("source details in the snapshot: %s", body)
			}
		})
	}
}
