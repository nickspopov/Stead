package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// The scale harness is opt-in: STEAD_ARCHIVE_SCALE=1 builds one synthetic
// store per size (STEAD_ARCHIVE_SCALE_SIZES, default 10000,365000) and runs
// every case in a fresh test process on its own copy of that store.
// STEAD_ARCHIVE_SCALE_REPORT names a JSON file for the results.
// STEAD_REQUIRE_BOUNDED=1 fails when a step or recovery reads the archive.

const (
	archiveTail       = 40   // visible rows after the summary
	archiveMediaEvery = 1000 // one old image per this many archived rows
	archiveRareMarker = "quillfeather-rare-marker"
	archiveRequest    = "Synthetic owner request."
)

var archiveCases = []string{"step", "reopen", "recovery", "search"}

type archiveResult struct {
	Case, Fixture   string
	Size            int
	OpenNS          int64
	OpenReads       archiveReads
	MeasuredNS      int64
	ProviderNS      int64 // from measured start to the provider call
	Reads           archiveReads
	Mallocs         uint64
	AllocBytes      uint64
	HeapInuse       uint64
	MaxRSS          int64
	VisibleHash     string
	VisibleMessages int
	VisibleBytes    int
	SearchHits      int
	SearchNS        []int64
	NeighborIdleNS  []int64
	NeighborBusyNS  []int64
	Overlapped      int // neighbour steps that ran while a search was in flight
}

// archiveRecorder answers every step with text and keeps the latest request.
type archiveRecorder struct {
	mu      sync.Mutex
	last    map[string]provider.Request
	entered time.Time
}

func (p *archiveRecorder) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[string]provider.Request{}
	}
	p.last[r.Conversation] = r
	p.entered = time.Now()
	return provider.Result{Text: "Synthetic answer."}, nil
}

var archiveDigits = regexp.MustCompile(`[0-9]+`)

// visible hashes the request with digit runs collapsed: message IDs and
// timestamps differ between fixture sizes, the window content must not.
func (p *archiveRecorder) visible(t *testing.T, id string) (string, int, int) {
	t.Helper()
	p.mu.Lock()
	r := p.last[id]
	p.mu.Unlock()
	data, err := json.Marshal(struct {
		System   string
		Messages []provider.Message
	}{r.System, r.Messages})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archiveDigits.ReplaceAll(data, []byte("#")))
	return hex.EncodeToString(sum[:8]), len(r.Messages), len(data)
}

func archivePNG(t *testing.T, side int, seed byte) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	x := uint32(seed) + 1
	for i := 0; i < len(img.Pix); i += 4 {
		x = x*1664525 + 1013904223
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(x>>24), byte(x>>16), byte(x>>8), 255
	}
	img.Set(0, 0, color.RGBA{seed, 0, 0, 255})
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	images, err := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(out.Bytes())}})
	if err != nil {
		t.Fatal(err)
	}
	return string(images)
}

// archiveGroup is one exchange of four rows: request, call, result, answer.
func archiveGroup(prefix string, n int, text string, images string) []store.Message {
	call := fmt.Sprintf("%s-call-%d", prefix, n)
	result := store.Message{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: `{"stdout":"` + text + ` result"}`}
	if images != "" {
		result.Images = json.RawMessage(images)
	}
	return []store.Message{
		{Role: "user", Text: text + " request", Source: store.Source{Kind: "owner"}},
		{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"print('` + text + `')"}`},
		result,
		{Role: "assistant", Text: text + " answer"},
	}
}

// buildArchiveFixture writes the main conversation (size rows: archive,
// summary over it, fixed tail) and a small neighbouring conversation.
func buildArchiveFixture(t *testing.T, path string, size int) (main, neighbor string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if main, err = st.CreateConversation(ctx); err != nil {
		t.Fatal(err)
	}
	if neighbor, err = st.CreateConversation(ctx); err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("Synthetic archived discussion of plans, checks and outcomes. ", 4)
	oldImage := archivePNG(t, 160, 1)
	var batch []store.Message
	var first, through int64
	flush := func() {
		ids, err := st.AppendBatch(ctx, main, batch)
		if err != nil {
			t.Fatal(err)
		}
		if first == 0 {
			first = ids[0]
		}
		through = ids[len(ids)-1]
		batch = batch[:0]
	}
	for n := 0; n < (size-archiveTail)/4; n++ {
		text := fmt.Sprintf("Archive item %d. %s", n, filler)
		images := ""
		if n%(archiveMediaEvery/4) == 0 {
			images = oldImage
		}
		batch = append(batch, archiveGroup("archive", n, text, images)...)
		if n == 7 {
			batch[len(batch)-4].Text += " " + archiveRareMarker
		}
		if len(batch) >= 4096 {
			flush()
		}
	}
	flush()
	if _, err = st.AddSummary(ctx, store.SummaryRecord{ConversationID: main, FromID: first, ThroughID: through, Text: "Synthetic summary of the archived history.", Model: "default/parent", CreatedNS: 1}, func(id int64) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"context:projection:" + main: json.RawMessage(fmt.Sprintf(`{"summaryId":%d}`, id))}, nil
	}); err != nil {
		t.Fatal(err)
	}
	visibleImage := archivePNG(t, 64, 2)
	for n := 0; n < archiveTail/4; n++ {
		images := ""
		if n == 0 {
			images = visibleImage
		}
		batch = append(batch, archiveGroup("tail", n, fmt.Sprintf("Visible tail item %c.", 'A'+n), images)...)
	}
	flush()
	for n := 0; n < 5; n++ {
		batch = append(batch, archiveGroup("neighbor", n, fmt.Sprintf("Neighbor item %c.", 'A'+n), "")...)
	}
	if _, err = st.AppendBatch(ctx, neighbor, batch); err != nil {
		t.Fatal(err)
	}
	return main, neighbor
}

func copyArchiveFixture(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal"} {
		src, err := os.Open(from + suffix)
		if os.IsNotExist(err) && suffix != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(to + suffix)
		if err == nil {
			_, err = io.Copy(dst, src)
			err = errors.Join(err, dst.Close())
		}
		src.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func archiveEngine(t *testing.T, st *store.Store, p provider.Client) *Engine {
	t.Helper()
	e := &Engine{Store: st, Memory: compactionMemory(t), Provider: p, Config: Config{Provider: "default", Model: "parent", Thinking: "medium"}}
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestArchiveScale(t *testing.T) {
	if os.Getenv("STEAD_ARCHIVE_SCALE") != "1" {
		t.Skip("set STEAD_ARCHIVE_SCALE=1 to run the archive scale harness")
	}
	sizes := os.Getenv("STEAD_ARCHIVE_SCALE_SIZES")
	if sizes == "" {
		sizes = "10000,365000"
	}
	var results []archiveResult
	for _, field := range strings.Split(sizes, ",") {
		size, err := strconv.Atoi(field)
		if err != nil || size < 76 || size%4 != 0 {
			t.Fatalf("size %q must be a multiple of 4 and at least 76", field)
		}
		dir := t.TempDir()
		fixture := filepath.Join(dir, "fixture.sqlite")
		started := time.Now()
		main, neighbor := buildArchiveFixture(t, fixture, size)
		info, err := os.Stat(fixture)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("size=%d fixture=%s bytes=%d built=%s", size, fixture, info.Size(), time.Since(started).Round(time.Millisecond))
		for _, name := range archiveCases {
			db := filepath.Join(dir, name+".sqlite")
			copyArchiveFixture(t, fixture, db)
			out := filepath.Join(dir, name+".json")
			cmd := exec.Command(os.Args[0], "-test.run=^TestArchiveScaleCase$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), "STEAD_ARCHIVE_SCALE=", "STEAD_ARCHIVE_SCALE_CASE="+name, "STEAD_ARCHIVE_SCALE_DB="+db, "STEAD_ARCHIVE_SCALE_OUT="+out, "STEAD_ARCHIVE_SCALE_MAIN="+main, "STEAD_ARCHIVE_SCALE_NEIGHBOR="+neighbor)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("case %s size %d: %v\n%s", name, size, err, output)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var result archiveResult
			if err = json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			result.Size, result.Fixture = size, fmt.Sprint(info.Size())
			result.MaxRSS = cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss
			if runtime.GOOS == "linux" {
				result.MaxRSS *= 1024
			}
			for _, suffix := range []string{"", "-wal", "-shm"} {
				os.Remove(db + suffix)
			}
			t.Logf("size=%d case=%s measured=%s provider=%s open=%s openReads=%+v reads=%+v mallocs=%d alloc=%d heap=%d maxrss=%d visible=%s/%d/%d search=%v hits=%d idle=%v busy=%v overlapped=%d",
				size, name, time.Duration(result.MeasuredNS), time.Duration(result.ProviderNS), time.Duration(result.OpenNS), result.OpenReads, result.Reads, result.Mallocs, result.AllocBytes, result.HeapInuse, result.MaxRSS,
				result.VisibleHash, result.VisibleMessages, result.VisibleBytes, durations(result.SearchNS), result.SearchHits, durations(result.NeighborIdleNS), durations(result.NeighborBusyNS), result.Overlapped)
			results = append(results, result)
		}
	}
	visible := map[string]string{}
	for _, r := range results {
		if want, ok := visible[r.Case]; ok && want != r.VisibleHash {
			t.Errorf("case %s: visible input differs between sizes (%s, size %d has %s)", r.Case, want, r.Size, r.VisibleHash)
		}
		visible[r.Case] = r.VisibleHash
		if r.Case == "search" && r.SearchHits != 1 {
			t.Errorf("size %d: rare search found %d hits, want 1", r.Size, r.SearchHits)
		}
		if os.Getenv("STEAD_REQUIRE_BOUNDED") != "1" {
			continue
		}
		phases := map[string]archiveReads{"open": r.OpenReads}
		if r.Case != "search" {
			phases["step"] = r.Reads
		}
		for phase, reads := range phases {
			if reads.Rows >= int64(min(r.Size, 1000)) {
				t.Errorf("size %d case %s %s: %d SQL rows read; want < %d", r.Size, r.Case, phase, reads.Rows, min(r.Size, 1000))
			}
			if r.Size >= 365000 && reads.QueryPages > 1500 {
				t.Errorf("size %d case %s %s: %d SQLite pages visited; want <= 1500", r.Size, r.Case, phase, reads.QueryPages)
			}
		}
	}
	if path := os.Getenv("STEAD_ARCHIVE_SCALE_REPORT"); path != "" {
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func durations(ns []int64) []time.Duration {
	out := make([]time.Duration, len(ns))
	for i, n := range ns {
		out[i] = time.Duration(n).Round(time.Microsecond)
	}
	return out
}

// TestArchiveScaleCase is one measured case in its own process, started by
// TestArchiveScale.
func TestArchiveScaleCase(t *testing.T) {
	name := os.Getenv("STEAD_ARCHIVE_SCALE_CASE")
	if name == "" {
		t.Skip("started by TestArchiveScale")
	}
	ctx := context.Background()
	path, main, neighbor := os.Getenv("STEAD_ARCHIVE_SCALE_DB"), os.Getenv("STEAD_ARCHIVE_SCALE_MAIN"), os.Getenv("STEAD_ARCHIVE_SCALE_NEIGHBOR")
	if name == "recovery" {
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = st.Append(ctx, main, store.Message{Role: "assistant", ToolCallID: "interrupted-call", ToolName: "python_repl", Arguments: `{"code":"print('interrupted')"}`}); err != nil {
			t.Fatal(err)
		}
		if err = st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	result := archiveResult{Case: name}
	var before, after runtime.MemStats
	p := &archiveRecorder{}
	measure := func(meter *archiveMeter, run func()) {
		runtime.GC()
		meter.reset()
		runtime.ReadMemStats(&before)
		started := time.Now()
		run()
		result.MeasuredNS = int64(time.Since(started))
		p.mu.Lock()
		if p.entered.After(started) {
			result.ProviderNS = int64(p.entered.Sub(started))
		}
		p.mu.Unlock()
		runtime.ReadMemStats(&after)
		result.Reads = meter.snapshot()
		result.Mallocs, result.AllocBytes, result.HeapInuse = after.Mallocs-before.Mallocs, after.TotalAlloc-before.TotalAlloc, after.HeapInuse
	}
	respond := func(e *Engine, id string) time.Duration {
		started := time.Now()
		if _, err := e.Respond(ctx, id, archiveRequest); err != nil {
			t.Fatal(err)
		}
		return time.Since(started)
	}
	visible := main
	opened := time.Now()
	st, meter := openMeasuredArchive(t, path)
	defer st.Close()
	e := archiveEngine(t, st, p)
	defer e.Close()
	result.OpenNS = int64(time.Since(opened))
	result.OpenReads = meter.snapshot()
	switch name {
	case "step":
		respond(e, main)
		measure(meter, func() { respond(e, main) })
	case "reopen":
		measure(meter, func() { respond(e, main) })
	case "recovery":
		measure(meter, func() { respond(e, main) })
		interrupted := 0
		p.mu.Lock()
		messages := p.last[main].Messages
		p.mu.Unlock()
		for _, m := range messages {
			if m.Role == "tool" && m.ToolCallID == "interrupted-call" && strings.Contains(m.Text, "interrupted before a durable result") {
				interrupted++
			}
		}
		if interrupted != 1 {
			t.Fatalf("provider saw %d interrupted results for the open call, want 1", interrupted)
		}
	case "search":
		respond(e, neighbor)
		for range 5 {
			result.NeighborIdleNS = append(result.NeighborIdleNS, int64(respond(e, neighbor)))
		}
		search := func() (time.Time, time.Time) {
			started := time.Now()
			raw, err := e.recallCapability(ctx, main, "recall.search", json.RawMessage(`{"query":"`+archiveRareMarker+`","scope":"all"}`))
			finished := time.Now()
			if err != nil {
				t.Error(err)
				return started, finished
			}
			var hits []store.RecallHit
			if err = json.Unmarshal(raw, &hits); err != nil {
				t.Error(err)
			}
			result.SearchHits = len(hits)
			result.SearchNS = append(result.SearchNS, int64(finished.Sub(started)))
			return started, finished
		}
		measure(meter, func() { search() })
		for range 3 {
			window := make(chan [2]time.Time)
			go func() {
				from, to := search()
				window <- [2]time.Time{from, to}
			}()
			started := time.Now()
			result.NeighborBusyNS = append(result.NeighborBusyNS, int64(respond(e, neighbor)))
			finished := time.Now()
			w := <-window
			if started.Before(w[1]) && w[0].Before(finished) {
				result.Overlapped++
			}
		}
		visible = neighbor
	default:
		t.Fatalf("unknown case %q", name)
	}
	result.VisibleHash, result.VisibleMessages, result.VisibleBytes = p.visible(t, visible)
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("STEAD_ARCHIVE_SCALE_OUT"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestArchiveMeterDetectsFullHistoryRead shows the meter tells a full history
// read, as an engine step does today, from a bounded one.
func TestArchiveMeterDetectsFullHistoryRead(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	main, _ := buildArchiveFixture(t, path, 1040)
	st, meter := openMeasuredArchive(t, path)
	defer st.Close()
	if _, err := st.Messages(ctx, main); err != nil {
		t.Fatal(err)
	}
	full := meter.snapshot()
	if full.Rows < 1040 || full.MediaBytes == 0 {
		t.Fatalf("full read measured as %+v", full)
	}
	meter.reset()
	if _, err := st.RecentMessages(ctx, main, 10); err != nil {
		t.Fatal(err)
	}
	if bounded := meter.snapshot(); bounded.Rows >= 100 || bounded.MediaBytes >= full.MediaBytes {
		t.Fatalf("bounded read measured as %+v after full %+v", bounded, full)
	}
}
