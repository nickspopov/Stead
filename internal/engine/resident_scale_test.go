package engine

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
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
	"modernc.org/sqlite"
)

// The Resident scale harness is opt-in: STEAD_RESIDENT_SCALE=1 builds one
// synthetic Resident store per size (STEAD_ARCHIVE_SCALE_SIZES, default
// 10000,365000) and runs every case in a fresh test process on its own copy.
// STEAD_RESIDENT_SCALE_REPORT names a JSON file for the results;
// STEAD_REQUIRE_BOUNDED=1 applies the read bounds.
//
// The fixture is a Resident folded before adaptive resolution: the archive
// fixture's rows, every residentFoldRows archived rows one L1 record, every
// residentFanIn records of a level one record of the next, written with
// AddFold and no summarizer, and the legacy projection those folds made: a
// contiguous prefix of the highest level, then the records of each lower
// level that no higher one covers, then the visible tail. Every answer
// carries native provider data. The first turn on it is the cold re-layout,
// measured on its own; the context manager then accepts its own projection,
// which later turns continue from.

const (
	residentFoldRows = 40
	residentFanIn    = 4
	residentFoldText = "I worked through synthetic archived exchanges: plans, checks and outcomes, with owner requests and my answers kept apart. "
)

// migrate: the cold re-layout of the legacy projection. step: a steady turn
// after it. restart and recovery: the re-layout, then a turn in a fresh
// engine, after an interrupted tool call for recovery. folds: store probes.
var residentCases = []string{"migrate", "step", "restart", "recovery", "folds"}

type residentResult struct {
	archiveResult
	Records int
	// Cold is the re-layout turn when it is not the measured one.
	ColdNS       int64
	Cold         archiveReads
	ColdNative   int64
	Native       int64 // rows read with native provider data
	Folds        []int64
	Levels       []int
	History      int   // raw rows the accepted projection shows
	Overlap      int   // shown raw rows inside a selected fold
	ShownMedia   int64 // media bytes of the shown raw rows
	Pairs        int   // fold notice and quote pairs in the request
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

// tail hashes the last archiveTail request messages, digit runs collapsed:
// the newest rows, which render raw whatever the size.
func (p *residentRecorder) tail(t *testing.T, id string) (string, int) {
	t.Helper()
	p.mu.Lock()
	r := p.last[id]
	p.mu.Unlock()
	data, err := json.Marshal(r.Messages[max(0, len(r.Messages)-archiveTail):])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archiveDigits.ReplaceAll(data, []byte("#")))
	return hex.EncodeToString(sum[:8]), len(r.System)
}

// pairs counts the request's fold pairs: a [host memory] notice naming [Fn]
// and the assistant quote of [Fn] right after it.
func (p *residentRecorder) pairs(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	messages, n := p.last[id].Messages, 0
	for i, m := range messages[:max(0, len(messages)-1)] {
		var fold int64
		if _, err := fmt.Sscanf(m.Text, "[host memory] Fold [F%d]", &fold); err != nil || m.Role != "user" {
			continue
		}
		if next := messages[i+1]; next.Role == "assistant" && strings.HasPrefix(next.Text, fmt.Sprintf("[F%d] ", fold)) {
			n++
		}
	}
	return n
}

// residentGroup is archiveGroup whose answer carries a native envelope of
// the engine's model, as a stored reply does.
func residentGroup(prefix string, n int, text, images string) []store.Message {
	group := archiveGroup(prefix, n, text, images)
	group[3].ProviderData = json.RawMessage(fmt.Sprintf(`{"version":1,"provider":"default","model":"parent","message":{"role":"assistant","provider":"default","model":"parent","api":"synthetic","content":[{"type":"thinking","thinking":"","thinkingSignature":"%s"}],"stopReason":"stop"}}`, strings.Repeat("s", 384)))
	return group
}

// buildResidentFixture writes the Resident with size rows (folded archive,
// then the fixed tail) and returns its ID, record count and legacy folds.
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
		batch = append(batch, residentGroup("archive", n, fmt.Sprintf("Archive item %d. %s", n, filler), images)...)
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
		batch = append(batch, residentGroup("tail", n, fmt.Sprintf("Visible tail item %c.", 'A'+n), images)...)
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
		t.Logf("size=%d bytes=%d records=%d legacyFolds=%d built=%s", size, info.Size(), records, len(folds), time.Since(started).Round(time.Millisecond))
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
			t.Logf("size=%d case=%s cold=%s coldReads=%+v coldNative=%d measured=%s provider=%s open=%s openReads=%+v reads=%+v native=%d mallocs=%d alloc=%d heap=%d maxrss=%d folds=%d levels=%v history=%d overlap=%d shownMedia=%d pairs=%d system=%d tail=%s/%d summaries=%d unanswered=%d probes=%+v",
				size, name, time.Duration(result.ColdNS), result.Cold, result.ColdNative, time.Duration(result.MeasuredNS), time.Duration(result.ProviderNS), time.Duration(result.OpenNS), result.OpenReads, result.Reads, result.Native, result.Mallocs, result.AllocBytes, result.HeapInuse, result.MaxRSS,
				len(result.Folds), result.Levels, result.History, result.Overlap, result.ShownMedia, result.Pairs, result.SystemBytes, result.TailHash, result.VisibleMessages, result.SummaryCalls, result.Unanswered, result.Probes)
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
		if limit := int64(min(r.Size, 1000)); r.OpenReads.Rows >= limit {
			t.Errorf("size %d case %s open: %d SQL rows read; want < %d", r.Size, r.Case, r.OpenReads.Rows, limit)
		}
		// A cold build may scan every row's metrics, but only the rows it
		// shows raw bring their native provider data.
		for phase, native := range map[string]int64{"cold": r.ColdNative, "measured": r.Native} {
			if native > int64(r.History) {
				t.Errorf("size %d case %s %s: %d rows read with native data, %d shown raw", r.Size, r.Case, phase, native, r.History)
			}
		}
		if r.Case == "step" {
			checkSteadyReads(t, r, 1000, r.Size >= 365000)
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

// checkSteadyReads bounds a steady step's reads by what it shows: the raw
// rows and fold records of its projection, the media of those rows (read
// for the estimate and again for the request), and a constant for state.
// Pages beyond those of the rows returned mean a scan.
func checkSteadyReads(t *testing.T, r residentResult, slack int64, pages bool) {
	t.Helper()
	if limit := int64(r.History+len(r.Folds)) + slack; r.Reads.Rows >= limit {
		t.Errorf("size %d steady step: %d SQL rows read; want < %d (%d shown raw, %d folds)", r.Size, r.Reads.Rows, limit, r.History, len(r.Folds))
	}
	if r.Reads.MediaBytes > 2*r.ShownMedia {
		t.Errorf("size %d steady step: %d media bytes read, %d shown", r.Size, r.Reads.MediaBytes, r.ShownMedia)
	}
	if limit := 1500 + r.Reads.Bytes/2048; pages && r.Reads.QueryPages > limit {
		t.Errorf("size %d steady step: %d SQLite pages visited; want <= %d", r.Size, r.Reads.QueryPages, limit)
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
	result := residentResult{archiveResult: archiveResult{Case: name}}
	p := &residentRecorder{}
	var (
		st     *store.Store
		e      *Engine
		meter  *archiveMeter
		native *atomic.Int64
	)
	// A restart keeps the memory repository, as the host does.
	mem := compactionMemory(t)
	open := func() {
		opened := time.Now()
		st, meter, native = openResidentArchive(t, path)
		e = &Engine{Store: st, Memory: mem, Provider: p, Config: Config{Provider: "default", Model: "parent", Thinking: "medium"}}
		if err := e.ConfigureContext(); err != nil {
			t.Fatal(err)
		}
		result.OpenNS = int64(time.Since(opened))
		result.OpenReads = meter.snapshot()
	}
	open()
	defer func() {
		e.Close()
		st.Close()
	}()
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
		native.Store(0)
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
		result.Reads, result.Native = meter.snapshot(), native.Load()
		result.Mallocs, result.AllocBytes, result.HeapInuse = after.Mallocs-before.Mallocs, after.TotalAlloc-before.TotalAlloc, after.HeapInuse
	}
	// cold re-lays the legacy projection and returns the projection the
	// context manager accepted with it.
	cold := func() contextmanager.Manifest {
		measure(turn)
		result.ColdNS, result.Cold, result.ColdNative = result.MeasuredNS, result.Reads, result.Native
		manifest, _, _, _ := checkResidentLayout(t, st, id)
		return manifest
	}
	var relaid contextmanager.Manifest
	switch name {
	case "migrate":
		measure(turn)
	case "step":
		relaid = cold()
		measure(turn)
	case "restart", "recovery":
		relaid = cold()
		e.Close()
		st.Close()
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
		open()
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
	manifest, levels, overlap, unanswered := checkResidentLayout(t, st, id)
	result.Folds, result.Levels, result.History, result.Overlap, result.Unanswered = manifest.Folds, levels, len(manifest.HistoryIDs), overlap, unanswered
	if result.Pairs = p.pairs(id); result.Pairs != len(manifest.Folds) {
		t.Errorf("request has %d fold pairs, the projection %d folds", result.Pairs, len(manifest.Folds))
	}
	for _, raw := range manifest.HistoryIDs {
		m, err := st.ConversationMessage(ctx, id, raw)
		if err != nil {
			t.Fatal(err)
		}
		result.ShownMedia += int64(len(m.Images) + len(m.Audio))
	}
	// This turn adds an answer and a request. A move is legal under
	// pressure; measure it without skipping the steady-read checks.
	if relaid.Resolution != nil {
		if manifest.Resolution == nil || manifest.Resolution.Sequence != relaid.Resolution.Sequence+1 {
			t.Fatal("accepted layout was not continued")
		}
		if !slices.Equal(manifest.Folds, relaid.Folds) {
			t.Logf("append changed cut on %s: %d to %d folds, %d to %d raw rows", manifest.Resolution.Path, len(relaid.Folds), len(manifest.Folds), len(relaid.HistoryIDs), len(manifest.HistoryIDs))
		}
	}
	return result
}

// checkResidentLayout checks the accepted projection against the stored
// conversation: chronological folds of the conversation ending at
// SummaryThrough, ascending raw rows, and together the conversation from its
// first message through the last raw row, the newest owner request, with
// no gap. A raw row may also lie inside a fold (it is protected there); it
// returns how many do, the folds' levels and the rows after the projection.
func checkResidentLayout(t *testing.T, st *store.Store, id string) (contextmanager.Manifest, []int, int, int) {
	t.Helper()
	ctx := context.Background()
	_, manifest := accepted(t, &Engine{Store: st}, id)
	type span struct{ from, through int64 }
	var folds, spans []span
	var levels []int
	var through int64
	for _, foldID := range manifest.Folds {
		r, err := st.Summary(ctx, foldID)
		if err != nil {
			t.Fatal(err)
		}
		if r.ConversationID != id || r.Level < 1 || r.FromID <= through || r.ThroughID < r.FromID {
			t.Fatalf("fold %d (L%d [m%d] to [m%d]) does not follow [m%d]", foldID, r.Level, r.FromID, r.ThroughID, through)
		}
		folds = append(folds, span{r.FromID, r.ThroughID})
		levels = append(levels, r.Level)
		through = r.ThroughID
	}
	if through != manifest.SummaryThrough {
		t.Fatalf("folds end at [m%d], boundary is [m%d]", through, manifest.SummaryThrough)
	}
	if len(manifest.HistoryIDs) == 0 {
		t.Fatal("accepted projection shows no raw row")
	}
	overlap, f, run := 0, 0, false
	for i, raw := range manifest.HistoryIDs {
		if i > 0 && raw <= manifest.HistoryIDs[i-1] {
			t.Fatalf("raw rows are not ascending at [m%d]", raw)
		}
		for f < len(folds) && folds[f].through < raw {
			spans, run = append(spans, folds[f]), false
			f++
		}
		switch {
		case f < len(folds) && folds[f].from <= raw:
			overlap++
		case run && spans[len(spans)-1].through+1 == raw:
			spans[len(spans)-1].through = raw
		default:
			spans, run = append(spans, span{raw, raw}), true
		}
	}
	spans = append(spans, folds[f:]...)
	after := make([]int64, len(spans))
	for i := range spans[1:] {
		after[i+1] = spans[i].through
	}
	next, err := st.NextMessageIDs(ctx, id, after)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range spans {
		if next[i] != s.from {
			t.Fatalf("the projection skips [m%d] to [m%d]", next[i], s.from)
		}
	}
	last := manifest.HistoryIDs[len(manifest.HistoryIDs)-1]
	if spans[len(spans)-1].through != last {
		t.Fatalf("fold to [m%d] follows the last raw row [m%d]", spans[len(spans)-1].through, last)
	}
	owner, err := st.ConversationMessage(ctx, id, last)
	if err != nil {
		t.Fatal(err)
	}
	if owner.Role != "user" || owner.Text != archiveRequest {
		t.Fatalf("the last raw row [m%d] is not the owner's request: %s %q", last, owner.Role, owner.Text)
	}
	rows, err := st.TimedMessagesFrom(ctx, id, last+1)
	if err != nil {
		t.Fatal(err)
	}
	return manifest, levels, overlap, len(rows)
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

// TestResidentStepReadsNoFoldedArchive is the harness's CI smoke: the
// re-layout of a three-level legacy projection and the steady step after it
// call no summarizer, and the steady step reads what it shows.
func TestResidentStepReadsNoFoldedArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	id, _, _ := buildResidentFixture(t, path, 2040)
	r := runResidentCase(t, "step", path, id)
	if r.SummaryCalls != 0 || r.Unanswered != 1 || r.ColdNative > int64(r.History) || r.Native > int64(r.History) {
		t.Fatalf("summarizer calls %d, unanswered %d, rows with native data %d cold and %d steady, %d shown raw", r.SummaryCalls, r.Unanswered, r.ColdNative, r.Native, r.History)
	}
	r.Size = 2040
	checkSteadyReads(t, r, 200, false)
}

// openResidentArchive is openMeasuredArchive that also counts the rows read
// with native provider data.
func openResidentArchive(t *testing.T, path string) (*store.Store, *archiveMeter, *atomic.Int64) {
	t.Helper()
	meter, native := new(archiveMeter), new(atomic.Int64)
	st, err := store.OpenWithConnector(path, func(dsn string) (driver.Connector, error) {
		c, err := sqlite.NewConnector(dsn)
		return residentConnector{archiveConnector{c, meter}, native}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, meter, native
}

type residentConnector struct {
	archiveConnector
	native *atomic.Int64
}

func (c residentConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.archiveConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return residentConn{conn.(archiveConn), c.native}, nil
}

type residentConn struct {
	archiveConn
	native *atomic.Int64
}

func (c residentConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.archiveConn.QueryContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	return residentRows{rows, slices.Index(rows.Columns(), "provider_data"), c.native}, nil
}

type residentRows struct {
	driver.Rows
	column int
	native *atomic.Int64
}

func (r residentRows) Next(values []driver.Value) error {
	if err := r.Rows.Next(values); err != nil {
		return err
	}
	if r.column >= 0 {
		switch v := values[r.column].(type) {
		case string:
			if v != "" {
				r.native.Add(1)
			}
		case []byte:
			if len(v) > 0 {
				r.native.Add(1)
			}
		}
	}
	return nil
}
