package apiserver

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/hostres"
	"github.com/nickspopov/stead/internal/localapi"
)

func queuedOf(t *testing.T, d *daemon, conv string) (int, localapi.Conversation) {
	t.Helper()
	list, err := d.client.Conversations(context.Background(), "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Conversations {
		if c.ID == conv {
			return c.Queued, c
		}
	}
	t.Fatalf("conversation %s not listed", conv)
	return 0, localapi.Conversation{}
}

func checkTotals(t *testing.T, r localapi.HostResources) {
	t.Helper()
	var rss int64
	var cpu float64
	measured := false
	for _, row := range r.Rows {
		rss += row.RSSBytes
		if row.CPUPercent != nil {
			cpu += *row.CPUPercent
			measured = true
		}
	}
	if r.Truncated || r.Processes != len(r.Rows) || r.RSSBytes != rss || measured != (r.CPUPercent != nil) || measured && *r.CPUPercent != cpu {
		t.Fatalf("totals do not match rows: %+v", r)
	}
}

func TestConversationsQueuedAndHostResources(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	info, err := d.client.Info(ctx)
	if err != nil || !slices.Contains(info.Capabilities, "host.resources") {
		t.Fatalf("capabilities %v %v", info.Capabilities, err)
	}
	first, err := d.client.HostResources(ctx)
	if err != nil || first.Status != localapi.HostStatusOK || first.CPUPercent != nil {
		t.Fatalf("first sample %+v %v", first, err)
	}
	daemonRow := slices.IndexFunc(first.Rows, func(p localapi.HostProcess) bool { return p.PID == os.Getpid() })
	if daemonRow < 0 || first.Rows[daemonRow].Role != localapi.HostRoleDaemon || first.Rows[daemonRow].CPUPercent != nil {
		t.Fatalf("daemon row missing: %+v", first.Rows)
	}
	checkTotals(t, first)

	busy, other := createLocal(t, d, "queued-a", ""), createLocal(t, d, "queued-b", "")
	// With the scheduler stopped an admitted input stays pending.
	if err = d.host.Tasks.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := d.client.Submit(ctx, "queued-1", busy, "first", localapi.ModeFollowUp)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := queuedOf(t, d, busy); n != 1 {
		t.Fatalf("queued %d, want 1", n)
	}
	if n, _ := queuedOf(t, d, other); n != 0 {
		t.Fatalf("other conversation queued %d, want 0", n)
	}
	if _, err = d.client.CancelQueued(ctx, "queued-cancel", busy, []string{pending.WorkID}); err != nil {
		t.Fatal(err)
	}
	if n, _ := queuedOf(t, d, busy); n != 0 {
		t.Fatalf("queued after cancel %d, want 0", n)
	}
	if _, err = d.client.Submit(ctx, "queued-2", busy, "second", localapi.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	if n, _ := queuedOf(t, d, busy); n != 1 {
		t.Fatalf("queued %d, want 1", n)
	}
	if err = d.host.Tasks.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		n, c := queuedOf(t, d, busy)
		if n == 0 && c.LastRun != nil && c.LastRun.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("input not consumed: queued %d %+v", n, c.LastRun)
		}
	}

	time.Sleep(hostres.CacheFor)
	second, err := d.client.HostResources(ctx)
	if err != nil || second.Status != localapi.HostStatusOK || second.CPUPercent == nil || second.Kernels < 1 {
		t.Fatalf("second sample %+v %v", second, err)
	}
	kernelRow := slices.IndexFunc(second.Rows, func(p localapi.HostProcess) bool { return p.Role == localapi.HostRoleKernel })
	if row := second.Rows[kernelRow]; row.ConversationID != busy || row.ProfileID != localapi.DefaultProfile || row.PPID != os.Getpid() {
		t.Fatalf("kernel row %+v", row)
	}
	if _, c := queuedOf(t, d, busy); second.Rows[kernelRow].ConversationTitle != c.Title || c.Title == "" {
		t.Fatalf("kernel row title %q, want the list title %q", second.Rows[kernelRow].ConversationTitle, c.Title)
	}
	daemonRow = slices.IndexFunc(second.Rows, func(p localapi.HostProcess) bool { return p.PID == os.Getpid() })
	if second.Rows[daemonRow].CPUPercent == nil {
		t.Fatalf("daemon cpu null on second sample: %+v", second.Rows[daemonRow])
	}
	checkTotals(t, second)
}
