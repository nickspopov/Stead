package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestResidentHeartbeat(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	beat := func(request localapi.ResidentHeartbeatRequest) (int, localapi.ResidentHeartbeatReply, localapi.Error) {
		t.Helper()
		body, _ := json.Marshal(request)
		status, data := raw(t, d, http.MethodPost, "/v1/profiles/default/resident/heartbeat", string(body))
		var reply localapi.ResidentHeartbeatReply
		var apiErr localapi.Error
		json.Unmarshal(data, &reply)
		json.Unmarshal(data, &apiErr)
		return status, reply, apiErr
	}
	request := localapi.ResidentHeartbeatRequest{Epoch: 1, RequestID: "hb-1", Name: "check-in", Prompt: "Look at what is due.", IntervalSeconds: 3600, Confirm: true}
	if status, _, e := beat(request); status != http.StatusNotFound || e.Details["reason"] != localapi.ReasonNoResident {
		t.Fatalf("no Resident: %d %+v", status, e)
	}
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request.ID = id
	for _, c := range []struct {
		name   string
		change func(*localapi.ResidentHeartbeatRequest)
		status int
		code   string
	}{
		{"unconfirmed", func(r *localapi.ResidentHeartbeatRequest) { r.Confirm = false }, http.StatusBadRequest, localapi.CodeInvalidRequest},
		{"overflow interval", func(r *localapi.ResidentHeartbeatRequest) { r.IntervalSeconds = 1<<55 + 3600 }, http.StatusBadRequest, localapi.CodeInvalidRequest},
		{"short interval", func(r *localapi.ResidentHeartbeatRequest) { r.IntervalSeconds = 30 }, http.StatusBadRequest, localapi.CodeInvalidRequest},
		{"empty prompt", func(r *localapi.ResidentHeartbeatRequest) { r.Prompt = " " }, http.StatusBadRequest, localapi.CodeInvalidRequest},
		{"stale epoch", func(r *localapi.ResidentHeartbeatRequest) { r.Epoch = 2 }, http.StatusConflict, localapi.CodeStaleTarget},
		{"another conversation", func(r *localapi.ResidentHeartbeatRequest) { r.ID = "other" }, http.StatusConflict, localapi.CodeStaleTarget},
	} {
		r := request
		r.RequestID = "bad-" + c.name[:5]
		c.change(&r)
		if status, _, e := beat(r); status != c.status || e.Code != c.code {
			t.Fatalf("%s: %d %+v", c.name, status, e)
		}
	}
	status, first, e := beat(request)
	if status != http.StatusOK || first.JobID == "" {
		t.Fatalf("schedule: %d %+v", status, e)
	}
	if status, again, _ := beat(request); status != http.StatusOK || again != first {
		t.Fatalf("retry: %d %+v", status, again)
	}
	changed := request
	changed.Prompt = "something else"
	if status, _, e := beat(changed); status != http.StatusConflict || e.Code != localapi.CodeConflict {
		t.Fatalf("same request, other payload: %d %+v", status, e)
	}
	jobs, err := d.client.Jobs(ctx, id)
	if err != nil || len(jobs.Jobs) != 1 {
		t.Fatalf("jobs: %+v %v", jobs, err)
	}
	job := jobs.Jobs[0]
	if job.ID != first.JobID || job.Kind != "heartbeat" || job.Source != "user" || job.IntervalSeconds != 3600 || !job.Enabled || job.LastOccurrence != nil || job.NextAt == nil || job.NextAt.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("job: %+v", job)
	}
	if receipt, err := d.client.ControlJob(ctx, "pause-1", localapi.CommandJobPause, job.ID); err != nil || receipt.Status != localapi.ReceiptSettled {
		t.Fatalf("pause while On: %+v %v", receipt, err)
	}

	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = d.host.Engine.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	fresh := request
	fresh.RequestID = "hb-2"
	if status, _, e := beat(fresh); status != http.StatusForbidden || e.Code != localapi.CodeReadOnly {
		t.Fatalf("Off: %d %+v", status, e)
	}
	if status, again, _ := beat(request); status != http.StatusOK || again != first {
		t.Fatalf("retry while Off: %d %+v", status, again)
	}
	for _, command := range []string{localapi.CommandJobResume, localapi.CommandJobCancel} {
		if _, err := d.client.ControlJob(ctx, command+"-off", command, job.ID); apiCode(err) != localapi.CodeReadOnly {
			t.Fatalf("%s while Off: %v", command, err)
		}
	}
	if err = d.host.Engine.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if receipt, err := d.client.ControlJob(ctx, "cancel-on", localapi.CommandJobCancel, job.ID); err != nil || receipt.Status != localapi.ReceiptSettled {
		t.Fatalf("cancel after On: %+v %v", receipt, err)
	}
	if jobs, err = d.client.Jobs(ctx, id); err != nil || len(jobs.Jobs) != 1 || !jobs.Jobs[0].Cancelled || jobs.Jobs[0].LastOccurrence != nil {
		t.Fatalf("after cancel: %+v %v", jobs, err)
	}
}

// Every acknowledged heartbeat survives an Off that races it, and every
// refused one left no job: answers to one request ID agree.
func TestResidentHeartbeatRacingOff(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		request string
		status  int
		job     string
	}
	answers := make(chan answer, 32)
	var wg sync.WaitGroup
	for i := range 32 {
		request := fmt.Sprintf("race-%d", i%8)
		wg.Go(func() {
			body, _ := json.Marshal(localapi.ResidentHeartbeatRequest{ID: id, Epoch: 1, RequestID: request, Name: request, Prompt: "Look at what is due.", IntervalSeconds: 3600, Confirm: true})
			status, data := raw(t, d, http.MethodPost, "/v1/profiles/default/resident/heartbeat", string(body))
			var reply localapi.ResidentHeartbeatReply
			json.Unmarshal(data, &reply)
			answers <- answer{request, status, reply.JobID}
		})
	}
	// Off begins once the first request is answered, while the rest are in flight.
	first := <-answers
	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	answers <- first
	close(answers)
	jobs, err := d.client.Jobs(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	exists := map[string]bool{}
	for _, job := range jobs.Jobs {
		exists[job.Name] = true
	}
	for a := range answers {
		if (a.status == http.StatusOK) != exists[a.request] || a.status != http.StatusOK && a.status != http.StatusForbidden {
			t.Fatalf("%s answered %d, job exists %t", a.request, a.status, exists[a.request])
		}
	}
}
