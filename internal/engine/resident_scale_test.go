package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// The Resident scale harness is opt-in: STEAD_RESIDENT_SCALE=1 builds one
// synthetic Resident store per size (STEAD_ARCHIVE_SCALE_SIZES, default
// 10000,365000) and runs every case in a fresh test process on its own copy.
// STEAD_RESIDENT_SCALE_REPORT names a JSON file for the results;
// STEAD_REQUIRE_BOUNDED=1 applies the archive harness's read bounds.
//
// The fixture is the archive fixture's rows, folded: every residentFoldRows
// archived rows are one L1 record, every residentFanIn records of a level
// one record of the next, written with AddFold and no summarizer. The
// accepted projection is written directly: the highest level, then the
// records of each lower level that no higher one covers (at most
// residentFanIn-1 per level, so the planner has nothing to merge), then the
// archive harness's visible tail verbatim.

const (
	residentFoldRows = 40
	residentFanIn    = 4
	residentFoldText = "I worked through synthetic archived exchanges: plans, checks and outcomes, with owner requests and my answers kept apart. "
)

var residentCases = []string{"step", "reopen", "recovery", "folds"}

type residentResult struct {
	archiveResult
	Records      int
	Folds        []int64
	Levels       []int
	SummaryCalls int64
	SystemBytes  int
	TailHash     string
	Unanswered   int // rows after the accepted history: the step's own answer
	Probes       map[string]archiveReads
}

// residentRecorder is archiveRecorder that also counts summarizer calls.
type residentRecorder struct {
	archiveRecorder
	summaries atomic.Int64
}

func (p *residentRecorder) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	if r.Purpose == "summary" {
		p.summaries.Add(1)
		return provider.Result{Text: "Synthetic fold."}, nil
	}
	return p.archiveRecorder.Complete(ctx, r)
}

// tail hashes the request messages only, digit runs collapsed.
func (p *residentRecorder) tail(t *testing.T, id string) (string, int) {
	t.Helper()
	p.mu.Lock()
	r := p.last[id]
	p.mu.Unlock()
	data, err := json.Marshal(r.Messages)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archiveDigits.ReplaceAll(data, []byte("#")))
	return hex.EncodeToString(sum[:8]), len(r.System)
}

// buildResidentFixture writes the Resident with size rows (folded archive,
// then the fixed tail) and returns its ID, record count and accepted folds.
func buildResidentFixture(t *testing.T, path string, size int) (string, int, []int64) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("Synthetic archived discussion of plans, checks and outcomes. ", 4)
	oldImage := archivePNG(t, 160, 1)
	var ids []int64
	var batch []store.Message
	flush := func() {
		added, err := st.AppendBatch(ctx, id, batch)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, added...)
		batch = batch[:0]
	}
	for n := 0; n < (size-archiveTail)/4; n++ {
		images := ""
		if n%(archiveMediaEvery/4) == 0 {
			images = oldImage
		}
		batch = append(batch, archiveGroup("archive", n, fmt.Sprintf("Archive item %d. %s", n, filler), images)...)
		if len(batch) >= 4096 {
			flush()
		}
	}
	flush()
	text := strings.Repeat(residentFoldText, 10)
	add := func(level int, from, through int64) store.SummaryRecord {
		r, err := st.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: from, ThroughID: through, Text: text, Model: "default/parent", CreatedNS: time.Now().UnixNano(), Level: level}, 1)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	var tier []store.SummaryRecord
	for i := 0; i < len(ids); i += residentFoldRows {
		tier = append(tier, add(1, ids[i], ids[i+residentFoldRows-1]))
	}
	records := len(tier)
	var leftovers [][]store.SummaryRecord
	for level := 2; len(tier) >= residentFanIn; level++ {
		var next []store.SummaryRecord
		whole := len(tier) / residentFanIn * residentFanIn
		for i := 0; i < whole; i += residentFanIn {
			next = append(next, add(level, tier[i].FromID, tier[i+residentFanIn-1].ThroughID))
		}
		leftovers = append(leftovers, tier[whole:])
		tier = next
		records += len(next)
	}
	folds := residentFoldIDs(tier)
	for i := len(leftovers) - 1; i >= 0; i-- {
		folds = append(folds, residentFoldIDs(leftovers[i])...)
	}
	through := ids[len(ids)-1]
	owner, err := st.ConversationMessage(ctx, id, through-3)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := st.ConversationMessage(ctx, id, through)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := json.Marshal(map[string]contextmanager.Manifest{"manifest": {Folds: folds, SummaryThrough: through, OwnerNS: owner.CreatedNS, TurnNS: turn.CreatedNS}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.PutState(ctx, "context:projection:"+id, projection); err != nil {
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
	return id, records, folds
}

func residentFoldIDs(records []store.SummaryRecord) []int64 {
	out := make([]int64, len(records))
	for i, r := range records {
		out[i] = r.ID
	}
	return out
}

func TestResidentScale(t *testing.T) {
	if os.Getenv("STEAD_RESIDENT_SCALE") != "1" {
		t.Skip("set STEAD_RESIDENT_SCALE=1 to run the Resident scale harness")
	}
	sizes := os.Getenv("STEAD_ARCHIVE_SCALE_SIZES")
	if sizes == "" {
		sizes = "10000,365000"
	}
	var results []residentResult
	for _, field := range strings.Split(sizes, ",") {
		size, err := strconv.Atoi(field)
		if err != nil || size < archiveTail+residentFoldRows || (size-archiveTail)%residentFoldRows != 0 {
			t.Fatalf("size %q must be %d plus a positive multiple of %d", field, archiveTail, residentFoldRows)
		}
		dir := t.TempDir()
		fixture := filepath.Join(dir, "fixture.sqlite")
		started := time.Now()
		id, records, folds := buildResidentFixture(t, fixture, size)
		info, err := os.Stat(fixture)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("size=%d bytes=%d records=%d folds=%d built=%s", size, info.Size(), records, len(folds), time.Since(started).Round(time.Millisecond))
		for _, name := range residentCases {
			db := filepath.Join(dir, name+".sqlite")
			copyArchiveFixture(t, fixture, db)
			out := filepath.Join(dir, name+".json")
			cmd := exec.Command(os.Args[0], "-test.run=^TestResidentScaleCase$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), "STEAD_RESIDENT_SCALE=", "STEAD_RESIDENT_SCALE_CASE="+name, "STEAD_ARCHIVE_SCALE_DB="+db, "STEAD_ARCHIVE_SCALE_OUT="+out, "STEAD_ARCHIVE_SCALE_MAIN="+id)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("case %s size %d: %v\n%s", name, size, err, output)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var result residentResult
			if err = json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			result.Size, result.Fixture, result.Records = size, fmt.Sprint(info.Size()), records
			result.MaxRSS = cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss
			if runtime.GOOS == "linux" {
				result.MaxRSS *= 1024
			}
			for _, suffix := range []string{"", "-wal", "-shm"} {
				os.Remove(db + suffix)
			}
			if name != "folds" && !slices.Equal(result.Folds, folds) {
				t.Errorf("size %d case %s: accepted folds %v, seeded %v", size, name, result.Folds, folds)
			}
			t.Logf("size=%d case=%s measured=%s provider=%s open=%s openReads=%+v reads=%+v mallocs=%d alloc=%d heap=%d maxrss=%d folds=%d levels=%v system=%d tail=%s/%d summaries=%d unanswered=%d probes=%+v",
				size, name, time.Duration(result.MeasuredNS), time.Duration(result.ProviderNS), time.Duration(result.OpenNS), result.OpenReads, result.Reads, result.Mallocs, result.AllocBytes, result.HeapInuse, result.MaxRSS,
				len(result.Folds), result.Levels, result.SystemBytes, result.TailHash, result.VisibleMessages, result.SummaryCalls, result.Unanswered, result.Probes)
			results = append(results, result)
		}
	}
	tails := map[string]string{}
	for _, r := range results {
		if r.SummaryCalls != 0 {
			t.Errorf("size %d case %s: %d summarizer calls, want 0", r.Size, r.Case, r.SummaryCalls)
		}
		if r.Case == "folds" {
			continue
		}
		if want, ok := tails[r.Case]; ok && want != r.TailHash {
			t.Errorf("case %s: visible tail differs between sizes (%s, size %d has %s)", r.Case, want, r.Size, r.TailHash)
		}
		tails[r.Case] = r.TailHash
		if os.Getenv("STEAD_REQUIRE_BOUNDED") != "1" {
			continue
		}
		for phase, reads := range map[string]archiveReads{"open": r.OpenReads, "step": r.Reads} {
			if reads.Rows >= int64(min(r.Size, 1000)) {
				t.Errorf("size %d case %s %s: %d SQL rows read; want < %d", r.Size, r.Case, phase, reads.Rows, min(r.Size, 1000))
			}
			if r.Size >= 365000 && reads.QueryPages > 1500 {
				t.Errorf("size %d case %s %s: %d SQLite pages visited; want <= 1500", r.Size, r.Case, phase, reads.QueryPages)
			}
		}
	}
	if path := os.Getenv("STEAD_RESIDENT_SCALE_REPORT"); path != "" {
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestResidentScaleCase is one measured case in its own process, started by
// TestResidentScale.
func TestResidentScaleCase(t *testing.T) {
	name := os.Getenv("STEAD_RESIDENT_SCALE_CASE")
	if name == "" {
		t.Skip("started by TestResidentScale")
	}
	result := runResidentCase(t, name, os.Getenv("STEAD_ARCHIVE_SCALE_DB"), os.Getenv("STEAD_ARCHIVE_SCALE_MAIN"))
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("STEAD_ARCHIVE_SCALE_OUT"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func runResidentCase(t *testing.T, name, path, id string) residentResult {
	t.Helper()
	ctx := context.Background()
	if name == "recovery" {
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = st.Append(ctx, id, store.Message{Role: "assistant", ToolCallID: "interrupted-call", ToolName: "python_repl", Arguments: `{"code":"print('interrupted')"}`}); err != nil {
			t.Fatal(err)
		}
		if err = st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	result := residentResult{archiveResult: archiveResult{Case: name}}
	p := &residentRecorder{}
	opened := time.Now()
	st, meter := openMeasuredArchive(t, path)
	defer st.Close()
	e := archiveEngine(t, st, p)
	defer e.Close()
	result.OpenNS = int64(time.Since(opened))
	result.OpenReads = meter.snapshot()
	// A turn ends when background preparation has released the gate.
	turn := func() {
		if _, err := e.Respond(ctx, id, archiveRequest); err != nil {
			t.Fatal(err)
		}
		s := e.get(id)
		s.gate <- struct{}{}
		<-s.gate
	}
	var before, after runtime.MemStats
	measure := func(run func()) {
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
	switch name {
	case "step":
		turn()
		measure(turn)
	case "reopen", "recovery":
		measure(turn)
	case "folds":
		result.Probes = residentFoldProbes(t, st, meter, id)
		result.SummaryCalls = p.summaries.Load()
		return result
	default:
		t.Fatalf("unknown case %q", name)
	}
	if name == "recovery" {
		interrupted := 0
		p.mu.Lock()
		for _, m := range p.last[id].Messages {
			if m.Role == "tool" && m.ToolCallID == "interrupted-call" && strings.Contains(m.Text, "interrupted before a durable result") {
				interrupted++
			}
		}
		p.mu.Unlock()
		if interrupted != 1 {
			t.Fatalf("provider saw %d interrupted results for the open call, want 1", interrupted)
		}
	}
	result.SummaryCalls = p.summaries.Load()
	result.VisibleHash, result.VisibleMessages, result.VisibleBytes = p.visible(t, id)
	result.TailHash, result.SystemBytes = p.tail(t, id)
	result.Folds, result.Levels, result.Unanswered = checkResidentLayout(t, st, id)
	return result
}

// checkResidentLayout checks that the accepted folds and history cover the
// conversation from its first message once each, without gaps, and returns
// the folds, their levels and the rows after the accepted history.
func checkResidentLayout(t *testing.T, st *store.Store, id string) ([]int64, []int, int) {
	t.Helper()
	ctx := context.Background()
	_, manifest := accepted(t, &Engine{Store: st}, id)
	var levels []int
	after := []int64{0}
	for i, foldID := range manifest.Folds {
		r, err := st.Summary(ctx, foldID)
		if err != nil {
			t.Fatal(err)
		}
		next, err := st.NextMessageIDs(ctx, id, after[i:i+1])
		if err != nil {
			t.Fatal(err)
		}
		if r.ConversationID != id || r.FromID != next[0] || r.ThroughID < r.FromID {
			t.Fatalf("fold %d (L%d [m%d] to [m%d]) does not follow [m%d]", foldID, r.Level, r.FromID, r.ThroughID, after[i])
		}
		levels = append(levels, r.Level)
		after = append(after, r.ThroughID)
	}
	if after[len(after)-1] != manifest.SummaryThrough {
		t.Fatalf("folds end at [m%d], boundary is [m%d]", after[len(after)-1], manifest.SummaryThrough)
	}
	rows, err := st.TimedMessagesFrom(ctx, id, manifest.SummaryThrough)
	if err != nil {
		t.Fatal(err)
	}
	rows = rows[1:]
	if len(rows) < len(manifest.HistoryIDs) {
		t.Fatalf("accepted history has %d rows, the conversation %d after the boundary", len(manifest.HistoryIDs), len(rows))
	}
	for i, want := range manifest.HistoryIDs {
		if rows[i].ID != want {
			t.Fatalf("accepted history row %d is [m%d], the conversation has [m%d]", i, want, rows[i].ID)
		}
	}
	return manifest.Folds, levels, len(rows) - len(manifest.HistoryIDs)
}

// residentFoldProbes meters the store reads of fold lookups and candidate
// writes on the large layout.
func residentFoldProbes(t *testing.T, st *store.Store, meter *archiveMeter, id string) map[string]archiveReads {
	t.Helper()
	ctx := context.Background()
	_, manifest := accepted(t, &Engine{Store: st}, id)
	top, err := st.Summary(ctx, manifest.Folds[0])
	if err != nil {
		t.Fatal(err)
	}
	tail, err := st.TimedMessagesFrom(ctx, id, manifest.SummaryThrough)
	if err != nil {
		t.Fatal(err)
	}
	tail = tail[1:]
	probes := map[string]archiveReads{}
	probe := func(name string, run func() error) {
		meter.reset()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		probes[name] = meter.snapshot()
	}
	probe("foldAtTop", func() error { _, err := st.FoldAt(ctx, id, top.Level, top.FromID); return err })
	probe("foldAtL1", func() error { _, err := st.FoldAt(ctx, id, 1, top.FromID); return err })
	probe("foldAtMissing", func() error {
		if _, err := st.FoldAt(ctx, id, 1, tail[0].ID); err == nil {
			return fmt.Errorf("found an L1 record at [m%d]", tail[0].ID)
		}
		return nil
	})
	probe("addFoldExisting", func() error {
		r, err := st.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: top.FromID, ThroughID: top.ThroughID, Text: "Late duplicate.", CreatedNS: 1, Level: top.Level}, 1)
		if err == nil && r.ID != top.ID {
			err = fmt.Errorf("duplicate start kept record %d, want %d", r.ID, top.ID)
		}
		return err
	})
	probe("addFoldL1", func() error {
		_, err := st.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: tail[0].ID, ThroughID: tail[3].ID, Text: "Synthetic candidate.", CreatedNS: 1, Level: 1}, 1)
		return err
	})
	return probes
}

// TestResidentStepReadsNoFoldedArchive is the harness's CI smoke: a step
// over a three-level layout reads no folded row and calls no summarizer.
func TestResidentStepReadsNoFoldedArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	id, _, folds := buildResidentFixture(t, path, 2040)
	r := runResidentCase(t, "reopen", path, id)
	if !slices.Equal(r.Folds, folds) || !slices.Equal(r.Levels, []int{3, 3, 3, 1, 1}) || r.SummaryCalls != 0 || r.Unanswered != 1 {
		t.Fatalf("folds %v levels %v (seeded %v), summarizer calls %d, unanswered %d", r.Folds, r.Levels, folds, r.SummaryCalls, r.Unanswered)
	}
	if r.Reads.Rows >= 200 || r.Reads.MediaBytes >= int64(len(archivePNG(t, 160, 1))) {
		t.Fatalf("step reads %+v", r.Reads)
	}
}
