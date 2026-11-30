package hostres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseClock(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"0:10.50":     10500 * time.Millisecond,
		"344:59.85":   344*time.Minute + 59850*time.Millisecond,
		"01:00:05":    time.Hour + 5*time.Second,
		"02-11:11:46": 59*time.Hour + 11*time.Minute + 46*time.Second,
		"1-00:00:00":  24 * time.Hour,
	} {
		if got, ok := parseClock(text); !ok || got != want {
			t.Errorf("parseClock(%q) = %v %v, want %v", text, got, ok, want)
		}
	}
	for _, bad := range []string{"", "12", "a:00", "1-2-3:00", "1:2:3:4"} {
		if _, ok := parseClock(bad); ok {
			t.Errorf("parseClock(%q) accepted", bad)
		}
	}
}

func TestAggregateRecordedSamples(t *testing.T) {
	reg := Registry{DaemonPID: 500, Kernels: map[int]string{600: "conv-k", 650: "conv-gone"},
		Shells: []Shell{{PID: 710, ID: "sh-1", ConversationID: "conv-s", Command: "export GOTOOLCHAIN=local; go test ./..."}},
		Titles: map[string]string{"conv-k": "Kernel owner", "conv-s": "w-tests"}}
	t0 := time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)

	processes, unparsed := Parse(fixture(t, "ps-1.txt"))
	if unparsed != 1 || len(processes) != 10 {
		t.Fatalf("parse: %d processes, %d unparsed", len(processes), unparsed)
	}
	first, previous := Aggregate(processes, reg, t0, nil, time.Time{})
	if first.CPUPercent != nil {
		t.Fatalf("first sample cpu = %v, want null", *first.CPUPercent)
	}
	// Selected: daemon 500, its descendants 600 601 610, shell group 710 711 and
	// the re-parented 712. Not: launchd, the monitor 700 (own session), WebKit 900.
	if first.Processes != 7 || first.Kernels != 1 || first.Truncated {
		t.Fatalf("first: processes %d kernels %d truncated %v", first.Processes, first.Kernels, first.Truncated)
	}
	if want := int64(40960+81920+1024+122880+2048+20480+204800) * 1024; first.RSSBytes != want {
		t.Fatalf("rss %d, want %d", first.RSSBytes, want)
	}
	if first.Status != localapi.HostStatusPartial || first.Reason != "1 registered processes exited during sampling" {
		t.Fatalf("vanished kernel 650: status %q reason %q", first.Status, first.Reason)
	}

	processes, unparsed = Parse(fixture(t, "ps-2.txt"))
	if unparsed != 0 {
		t.Fatalf("unparsed %d", unparsed)
	}
	delete(reg.Kernels, 650)
	second, _ := Aggregate(processes, reg, t0.Add(5*time.Second), previous, t0)
	if second.Status != localapi.HostStatusOK {
		t.Fatalf("status %q %q", second.Status, second.Reason)
	}
	type want struct {
		role, name, conversation, shell string
		cpu                             float64 // -1 = null
		rss                             int64
	}
	wants := map[int]want{
		500: {localapi.HostRoleDaemon, "stead", "", "", 10, 40960},
		600: {localapi.HostRoleKernel, "python3.13", "conv-k", "", 40, 92160},
		601: {localapi.HostRoleOther, "sleep", "", "", 0, 1024},
		610: {localapi.HostRoleProvider, "node", "", "", 5, 122880},
		710: {localapi.HostRoleShell, "bash", "conv-s", "sh-1", 0, 2048},
		711: {localapi.HostRoleShell, "go", "conv-s", "sh-1", -1, 10240}, // pid reused: no delta
		712: {localapi.HostRoleShell, "Google Chrome He", "conv-s", "sh-1", 20, 204800},
	}
	if len(second.Rows) != len(wants) {
		t.Fatalf("rows %+v", second.Rows)
	}
	var rss int64
	var cpu float64
	for i, row := range second.Rows {
		w, ok := wants[row.PID]
		if !ok {
			t.Fatalf("unexpected row %+v", row)
		}
		if i > 0 && second.Rows[i-1].RSSBytes < row.RSSBytes {
			t.Fatalf("rows not sorted by rss: %+v", second.Rows)
		}
		if row.Role != w.role || row.Name != w.name || row.ConversationID != w.conversation || row.ShellID != w.shell || row.RSSBytes != w.rss*1024 {
			t.Errorf("row %d = %+v, want %+v", row.PID, row, w)
		}
		if title := map[string]string{"conv-k": "Kernel owner", "conv-s": "w-tests"}[row.ConversationID]; row.ConversationTitle != title {
			t.Errorf("row %d title %q, want %q", row.PID, row.ConversationTitle, title)
		}
		if command := map[string]string{"sh-1": "go test"}[row.ShellID]; row.Command != command {
			t.Errorf("row %d command %q, want %q", row.PID, row.Command, command)
		}
		if (row.ConversationID != "") != (row.ProfileID == localapi.DefaultProfile) {
			t.Errorf("row %d profile %q", row.PID, row.ProfileID)
		}
		if w.cpu < 0 {
			if row.CPUPercent != nil {
				t.Errorf("row %d cpu %v, want null", row.PID, *row.CPUPercent)
			}
			continue
		}
		if row.CPUPercent == nil || abs(*row.CPUPercent-w.cpu) > 1e-9 {
			t.Errorf("row %d cpu %v, want %v", row.PID, row.CPUPercent, w.cpu)
			continue
		}
		cpu += *row.CPUPercent
		rss += row.RSSBytes
	}
	rss += 10240 * 1024
	if second.CPUPercent == nil || abs(*second.CPUPercent-cpu) > 1e-9 || abs(cpu-75) > 1e-9 || second.RSSBytes != rss {
		t.Fatalf("totals cpu %v rss %d, want %v %d", second.CPUPercent, second.RSSBytes, cpu, rss)
	}
	if got := second.Rows[0].StartedAt; !got.Equal(t0.Add(-2 * time.Hour)) {
		t.Fatalf("started_at %v", got)
	}
}

func TestCommandName(t *testing.T) {
	for command, want := range map[string]string{
		"export GOTOOLCHAIN=local; GO=$HOME/.local/go/bin/go; cd /repo && \"$GO\" test -race ./internal/x/": "go test",
		"npm run build":                                       "npm run",
		"cd desktop/frontend && npx vitest run":               "npx vitest",
		"PYTHONPATH=. /usr/bin/python3.13 -m unittest":        "python3.13",
		"STEAD_HOME=/tmp/h ./stead host --root /tmp/r":        "stead host",
		"\n  node scripts/web-smoke.mjs --stead /tmp/stead\n": "node",
		"if true; then go test ./...; fi":                     "go test",
		"for i in 1 2; do make check; done":                   "make",
		"git status --short":                                  "git status",
		// Only the fixed table: secrets, script names and free words never reach the label.
		`AUTH="Bearer sk-SECRET123" curl -s https://api.example/x`:   "curl",
		`PASSWORD='hunter2 extra' ./deploy.sh`:                       "",
		`TOKEN="a=b c" run`:                                          "",
		`export X="value SYNTHETIC_MARKER"; go test`:                 "go test",
		"echo SYNTHETIC_MARKER":                                      "",
		"./sk-live-SECRET123.sh --go":                                "",
		"/tmp/ghp_abc123def/run.sh":                                  "",
		"go hunter2":                                                 "go",
		"git zqxwvmplk":                                              "git",
		"npm qwertyuiop":                                             "npm",
		"sshpass hunter2 ssh host":                                   "",
		"curl https://hooks.slack.com/services/T000/B000/XXXXsecret": "curl",
		"git clone https://ghp_tok@github.com/a/b.git":               "git clone",
		`"go" test`:            "",
		"KEY=/opt/sk-123 $KEY": "",
		"export A=1":           "",
		"$UNSET run":           "",
	} {
		if got := CommandName(command); got != want {
			t.Errorf("CommandName(%q) = %q, want %q", command, got, want)
		}
	}
	for _, c := range []struct{ command, process, want string }{
		{"./sk-live-SECRET123.sh", "sk-live-SECRET1", "command"},
		{"./build-it.sh", "bash", "bash"},
		{"go test ./...", "go", "go test"},
	} {
		if got := ShellLabel(c.command, c.process); got != c.want {
			t.Errorf("ShellLabel(%q, %q) = %q, want %q", c.command, c.process, got, c.want)
		}
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func TestAggregateTruncatesRows(t *testing.T) {
	processes := []Process{{PID: 1, PPID: 0, PGID: 1, Name: "stead"}}
	for pid := 2; pid <= localapi.MaxHostRows+5; pid++ {
		processes = append(processes, Process{PID: pid, PPID: 1, PGID: 1, RSSBytes: int64(pid), Name: "x"})
	}
	result, _ := Aggregate(processes, Registry{DaemonPID: 1}, time.Now(), nil, time.Time{})
	if result.Processes != localapi.MaxHostRows+5 || len(result.Rows) != localapi.MaxHostRows || !result.Truncated || result.Rows[0].PID != localapi.MaxHostRows+5 {
		t.Fatalf("processes %d rows %d truncated %v first %d", result.Processes, len(result.Rows), result.Truncated, result.Rows[0].PID)
	}
}

func TestSamplerCachesAndReportsFailures(t *testing.T) {
	calls := 0
	s := &Sampler{PS: func(context.Context) ([]byte, int, error) { calls++; return fixture(t, "ps-1.txt"), 0, nil }}
	registry := func(context.Context) (Registry, error) { return Registry{DaemonPID: 500}, nil }
	first, took := s.Sample(context.Background(), registry)
	if took <= 0 || first.Status != localapi.HostStatusPartial || first.Reason != "1 ps lines could not be parsed" {
		t.Fatalf("first %v %q %q", took, first.Status, first.Reason)
	}
	if _, took = s.Sample(context.Background(), registry); took != 0 || calls != 1 {
		t.Fatalf("cached sample: took %v, ps calls %d", took, calls)
	}
	s = &Sampler{PS: func(context.Context) ([]byte, int, error) { return nil, 0, errors.New("exec: no ps") }}
	if r, _ := s.Sample(context.Background(), registry); r.Status != localapi.HostStatusUnavailable || r.Reason != "ps: exec: no ps" || r.Rows == nil {
		t.Fatalf("unavailable %+v", r)
	}
}

// TestSampleThisProcess runs the real ps once and logs how long a sample takes.
func TestSampleThisProcess(t *testing.T) {
	s := NewSampler()
	registry := func(context.Context) (Registry, error) { return Registry{DaemonPID: os.Getpid()}, nil }
	r, took := s.Sample(context.Background(), registry)
	t.Logf("host sample took %v (%d processes)", took, r.Processes)
	if r.Status != localapi.HostStatusOK || r.Processes < 1 || r.Rows[0].RSSBytes <= 0 {
		t.Fatalf("sample %+v", r)
	}
	for _, row := range r.Rows {
		if row.Name == "ps" {
			t.Fatalf("the sampling ps is a row: %+v", r.Rows)
		}
	}
}
