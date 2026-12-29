package context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

// screenshots are the sizes in bytes of the images that 35 tool results
// brought in one long run, 10.6 MB together.
var screenshots = [][]int{{136944, 120819}, {156135}, {98832}, {98826, 166908}, {194169, 129051}, {161625, 161625}, {166728, 111180}, {132777}, {90159, 205140}, {90192, 132792}, {152496, 211032}, {185370, 199527}, {199071, 169875}, {169227, 215211}, {109266, 158772}, {177822, 177822}, {161430}, {109329, 117654}, {151746, 162216}, {209796, 190071}, {204132, 181533}, {372687, 356691}, {122676, 112362}, {173340}, {199227, 220131}, {173340, 211566}, {81333, 87411}, {71628}, {182889, 71988}, {226197, 195609}, {216558, 195993}, {222195, 201864}, {209895, 220785}, {98961}, {200034, 220782}}

// screens is a row's images: decodable 1440x900 headers padded to sizes, each
// with its own last byte.
func screens(t testing.TB, seed int, sizes ...int) json.RawMessage {
	t.Helper()
	var head bytes.Buffer
	if err := png.Encode(&head, image.NewGray(image.Rect(0, 0, 1440, 900))); err != nil {
		t.Fatal(err)
	}
	var items []map[string]string
	for i, size := range sizes {
		data := append(bytes.Clone(head.Bytes()), make([]byte, max(1, size-head.Len()))...)
		data[len(data)-1] = byte(seed*2 + i)
		items = append(items, map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(data)})
	}
	raw, _ := json.Marshal(items)
	return raw
}

func shot(t testing.TB, n int, images json.RawMessage) []store.Message {
	call := fmt.Sprintf("shot-%d", n)
	return []store.Message{
		{Role: "assistant", Text: fmt.Sprintf("Checking view %d.", n), Source: store.Source{Kind: "assistant"}},
		{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: fmt.Sprintf(`{"code":"shot(%d)"}`, n)},
		{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: fmt.Sprintf(`{"stdout":"view %d"}`, n), Images: images},
	}
}

type mediaFixture struct {
	*testing.T
	db       *store.Store
	path, id string
	cfg      Config
	settings store.ResidentSettings
	folds    *fakeFolds
	mem      *fixedMemory
	m        *Manager
}

func newMediaFixture(t *testing.T) *mediaFixture {
	t.Helper()
	f := &mediaFixture{T: t, path: filepath.Join(t.TempDir(), "state.sqlite"), folds: &fakeFolds{}, mem: &fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "memory"}}}
	f.cfg = Config{Model: "openai-codex/gpt-6.3-astra", ContextTokens: 872000, FoldImages: true}
	f.settings = store.DefaultResidentSettings()
	f.settings.BudgetTokens, f.settings.TailTokens = 400000, 200000
	f.open()
	var err error
	if f.id, err = f.db.CreateResident(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.db.Close() })
	return f
}

// open is a start of the host: nothing in memory survives it.
func (f *mediaFixture) open() {
	f.Helper()
	if f.db != nil {
		f.db.Close()
	}
	var err error
	if f.db, err = store.Open(f.path); err != nil {
		f.Fatal(err)
	}
	f.m = f.manager()
}

func (f *mediaFixture) manager() *Manager {
	f.Helper()
	m, err := NewWithResolver(f.mem, f.db, func(context.Context, string) (Config, SummarizeFunc, error) {
		return f.cfg, f.folds.summarize, nil
	})
	if err != nil {
		f.Fatal(err)
	}
	return m
}

func (f *mediaFixture) add(rows ...store.Message) []int64 {
	f.Helper()
	ids, err := f.db.AppendBatch(context.Background(), f.id, rows)
	if err != nil {
		f.Fatal(err)
	}
	return ids
}

func (f *mediaFixture) build() Assembly {
	f.Helper()
	a, err := f.m.BuildStep(context.Background(), f.id, "base", f.settings)
	if err != nil {
		f.Fatal(err)
	}
	return a
}

// accept commits a step whose request the provider counted as tokens.
func (f *mediaFixture) accept(a Assembly, tokens int) {
	f.Helper()
	if err := a.RecordResidentUsage(f.id, f.cfg.Model, tokens); err != nil {
		f.Fatal(err)
	}
	if err := f.db.PutStates(context.Background(), a.Accept); err != nil {
		f.Fatal(err)
	}
}

func (f *mediaFixture) prepare() int {
	f.Helper()
	n, err := f.m.Prepare(context.Background(), f.id, f.settings, 1, 1000)
	if err != nil {
		f.Fatal(err)
	}
	return n
}

func (f *mediaFixture) owner(text string, images json.RawMessage) int64 {
	f.Helper()
	return f.add(store.Message{Role: "user", Text: text, Images: images, Source: store.Source{Kind: "owner", Via: "local"}})[0]
}

// backlog writes text-only exchanges of about tokens estimated tokens.
func (f *mediaFixture) backlog(tokens int) {
	f.Helper()
	var rows []store.Message
	for i := range tokens / 1000 {
		rows = append(rows,
			store.Message{Role: "user", Text: fmt.Sprintf("ask %d ", i) + strings.Repeat("q", 1470), Source: store.Source{Kind: "owner", Via: "local"}},
			store.Message{Role: "assistant", Text: fmt.Sprintf("answer %d ", i) + strings.Repeat("a", 1470)})
	}
	f.add(rows...)
}

// sameButMedia requires got to be the stored rows in full: the text of each,
// with either its media or their label. It returns the rows with media.
func (f *mediaFixture) sameButMedia(got []store.Message) map[int64]bool {
	f.Helper()
	stored, err := f.db.TimedMessagesFrom(context.Background(), f.id, 0)
	if err != nil {
		f.Fatal(err)
	}
	if len(got) != len(stored) {
		f.Fatalf("%d rows of %d", len(got), len(stored))
	}
	shown := map[int64]bool{}
	for i, want := range stored {
		row := got[i]
		if row.ID != want.ID || row.Role != want.Role || row.Arguments != want.Arguments || !strings.HasPrefix(row.Text, want.Text) || !reflect.DeepEqual(row.Source, want.Source) {
			f.Fatalf("[m%d] changed", want.ID)
		}
		label := fmt.Sprintf("stead.recall.image(%d, index)", want.ID)
		switch {
		case len(want.Images) == 0:
		case len(row.Images) == 0:
			if !strings.Contains(row.Text, label) {
				f.Fatalf("[m%d] lost its images without a label", want.ID)
			}
		case !bytes.Equal(row.Images, want.Images) || strings.Contains(row.Text, label):
			f.Fatalf("[m%d]: wrong images, or a label beside them", want.ID)
		default:
			shown[want.ID] = true
		}
	}
	return shown
}

// blocks are the content blocks of a request, a response's reasoning included,
// each as the digest of the request up to it.
func blocks(a Assembly) [][32]byte {
	var out [][32]byte
	sum := sha256.New()
	add := func(parts ...string) {
		for _, p := range parts {
			fmt.Fprintf(sum, "%d:%s", len(p), p)
		}
		out = append(out, [32]byte(sum.Sum(nil)))
	}
	role := ""
	for _, m := range a.History {
		if m.Role == "assistant" && role != "assistant" {
			add("reasoning")
		}
		role = m.Role
		add(m.Role, m.Text, m.Arguments, string(m.Images), string(m.Audio))
	}
	return out
}

// cachedBlocks is how much of a request a provider reads from cache when each
// earlier request left one entry, at its end, and only the last 20 blocks are
// searched for one.
func cachedBlocks(now [][32]byte, entries map[[32]byte]bool) int {
	for n := len(now); n > max(0, len(now)-20); n-- {
		if entries[now[n-1]] {
			return n
		}
	}
	return 0
}

func wire(a Assembly) []byte {
	var b bytes.Buffer
	b.WriteString(a.System)
	for _, m := range a.History {
		fmt.Fprintf(&b, "%s\x00%s\x00%s\x00%s\x00%s\n", m.Role, m.Text, m.Arguments, m.Images, m.Audio)
	}
	return b.Bytes()
}

// The incident: more text than the recent window, near the budget, then one
// long run of screenshots, with and without a word between the calls. A twin
// lives the same run without images. The images must fold nothing: the layout
// and the fold calls stay the twin's in every step, after a restart and in
// preparation. Each step still shows the latest view, and a provider that searches
// a short way back still finds the unchanged part cached.
func TestResidentScreenshotsNeverFoldText(t *testing.T) {
	for _, c := range []struct {
		scale  int
		silent bool
	}{{100, false}, {180, true}} {
		t.Run(fmt.Sprintf("%d%% silent=%v", c.scale, c.silent), func(t *testing.T) {
			f, twin := newMediaFixture(t), newMediaFixture(t)
			for _, x := range []*mediaFixture{f, twin} {
				x.backlog(362000)
				x.owner("Polish the interface.", nil)
				x.accept(x.build(), 362000)
				if x.prepare() == 0 {
					t.Fatal("the fixture leaves nothing foldable before the images")
				}
			}
			start := f.build()
			last, total, moves, resent, peak := wire(start), 0, 0, 0, 0
			// The run's own calls: blocking ones delay an answer, background
			// ones prepare folds between runs. The setup above made the rest.
			setup, blocking, plainBlocking := f.folds.calls(), 0, 0
			before := blocks(start)
			entries, rewritten := map[[32]byte]bool{before[len(before)-1]: true}, 0
			misses := 0
			for n, sizes := range screenshots {
				scaled := make([]int, len(sizes))
				for i, size := range sizes {
					scaled[i] = size * c.scale / 100
					total += scaled[i]
				}
				rows, bare := shot(t, n, screens(t, n, scaled...)), shot(t, n, nil)
				if c.silent {
					rows, bare = rows[1:], bare[1:]
				}
				ids := f.add(rows...)
				twin.add(bare...)
				was, plainWas := f.folds.calls(), twin.folds.calls()
				a, plain := f.build(), twin.build()
				blocking += f.folds.calls() - was
				plainBlocking += twin.folds.calls() - plainWas
				b, view := a.Manifest.Budget, ids[len(ids)-1]
				if shown := f.sameButMedia(a.History); !shown[view] || b.ImageBytes > 4<<20 || b.EstimateBasis != "usage" {
					t.Fatalf("step %d: latest shown %v, %+v", n, shown[view], b)
				}
				if len(a.Manifest.Folds) != 0 || len(plain.Manifest.Folds) != 0 {
					t.Fatalf("step %d: folds %v, without images %v", n, a.Manifest.Folds, plain.Manifest.Folds)
				}
				peak = max(peak, b.ImageBytes)
				if n%9 == 4 {
					f.open()
					if again := f.build(); !bytes.Equal(wire(again), wire(a)) || again.Manifest.Budget != b {
						t.Fatalf("step %d: a restart changed the request", n)
					}
				}
				now := wire(a)
				common := sort.Search(min(len(last), len(now)), func(n int) bool { return !bytes.Equal(last[:n+1], now[:n+1]) })
				if common < len(last) {
					moves++
					resent += len(now) - common
				}
				last = now
				parts := blocks(a)
				hit := cachedBlocks(parts, entries)
				if hit == 0 {
					misses++
				}
				rewritten += len(parts) - hit
				entries[parts[len(parts)-1]] = true
				f.accept(a, 362000+n*400+b.MediaTokens)
				twin.accept(plain, 362000+n*400)
				if n%7 == 6 {
					f.prepare()
					twin.prepare()
				}
				if f.folds.calls() != twin.folds.calls() {
					t.Fatalf("step %d: %d fold calls, %d without images", n, f.folds.calls(), twin.folds.calls())
				}
			}
			if blocking != 0 || plainBlocking != 0 {
				t.Fatalf("%d fold calls delayed a step, %d without images", blocking, plainBlocking)
			}
			if c.scale == 100 && total < 10613000 || c.scale == 180 && total <= MaxImageBytes || misses > 2 {
				t.Fatalf("%d bytes in all, %d blocks written again, %d cache misses", total, rewritten, misses)
			}
			t.Logf("images %d bytes, at most %d sent; the prefix moved in %d of %d steps, %d wire bytes after it in all; %d steps out of the cache's 20-block reach, %d of %d blocks written per step on average; fold calls in the run: blocking %d, for text alone %d; background %d, for text alone %d; before the images %d", total, peak, moves, len(screenshots), resent, misses, rewritten/len(screenshots), len(blocks(f.build())), blocking, plainBlocking, f.folds.calls()-setup-blocking, twin.folds.calls()-setup-plainBlocking, setup)
		})
	}
}

// A layout accepted by a release that sent every image keeps its price: the
// first step hides the old ones without a fold and without losing the anchor.
func TestResidentImagesOfAnEarlierReleaseLeaveWithoutFolding(t *testing.T) {
	f := newMediaFixture(t)
	f.backlog(362000)
	f.owner("Polish the interface.", nil)
	for n := range 30 {
		f.add(shot(t, n, screens(t, n, screenshots[n]...))...)
	}
	a := f.build()
	media, decoded, labels := 0, 0, 0
	shown := f.sameButMedia(a.History)
	for _, r := range f.m.indexes[f.id].rows {
		media += r.media
		decoded += r.decoded
		if !shown[r.id] {
			labels += r.label
		}
	}
	old := a.Manifest
	old.Budget.ByteInputTokens += media - old.Budget.MediaTokens - labels
	old.Budget.MediaTokens, old.Budget.ImageBytes = media, decoded
	delete(a.Accept, mediaKey(f.id))
	raw, _ := json.Marshal(projection{Manifest: old, Measure: a.measure})
	a.Accept["context:projection:"+f.id] = raw
	a.Manifest = old
	f.accept(a, 372000+media)
	f.add(store.Message{Role: "assistant", Text: "Next.", Source: store.Source{Kind: "assistant"}})
	next := f.build()
	b := next.Manifest.Budget
	if f.folds.calls() != 0 || len(next.Manifest.Folds) != 0 || b.EstimateBasis != "usage" {
		t.Fatalf("%d calls, folds %v, %+v", f.folds.calls(), next.Manifest.Folds, b)
	}
	if want := 372000 + b.MediaTokens; b.Level() < want || b.Level() > want+5000 {
		t.Fatalf("estimate %d, want about %d: %+v", b.Level(), want, b)
	}
}

// What people attached outlives screenshots, and the newest request keeps its
// images whatever tools show after it.
func TestResidentAttachmentsOutliveScreenshots(t *testing.T) {
	f := newMediaFixture(t)
	earlier := f.owner("The first design.", screens(t, 1, 900000, 900000))
	var shots []int64
	for n := range 12 {
		shots = append(shots, f.add(shot(t, n, screens(t, n, 200000, 200000))...)[2])
	}
	request := f.owner("Compare these.", screens(t, 2, 3<<20, 3<<20))
	shots = append(shots, f.add(shot(t, 12, screens(t, 12, 37<<20/10))...)[2])
	shown := f.sameButMedia(f.build().History)
	if !shown[earlier] || !shown[request] || !shown[shots[12]] {
		t.Fatalf("shown %v", shown)
	}
	for _, id := range shots[:12] {
		if shown[id] {
			t.Fatalf("[m%d] stayed over the shared limit: %v", id, shown)
		}
	}
	// Attachments have a window of their own, the newest request last to go.
	for n := range 5 {
		request = f.owner(fmt.Sprintf("More %d.", n), screens(t, 20+n, 2<<20))
	}
	a := f.build()
	if shown = f.sameButMedia(a.History); shown[earlier] || !shown[request] || a.Manifest.Budget.ImageBytes > MaxImageBytes || f.folds.calls() != 0 {
		t.Fatalf("shown %v, %+v", shown, a.Manifest.Budget)
	}
}

// The current request and the latest view must both be sent. When one request
// cannot carry them, the step fails before any fold, and says so; the next
// input ends the conflict instead of leaving the conversation stuck.
func TestResidentRequiredMediaOverTheLimitFailWithoutFolding(t *testing.T) {
	f := newMediaFixture(t)
	f.backlog(450000)
	request := f.owner("Compare these.", screens(t, 1, 5<<20, 5<<20))
	view := f.add(shot(t, 1, screens(t, 2, 3<<20))...)[2]
	for range 2 {
		_, err := f.m.BuildStep(context.Background(), f.id, "base", f.settings)
		if !errors.Is(err, ErrMedia) || !errors.Is(err, ErrBudget) || f.folds.calls() != 0 {
			t.Fatalf("%v after %d fold calls", err, f.folds.calls())
		}
		f.open()
	}
	f.add(store.Message{Role: "user", Text: "[heartbeat]", Source: store.Source{Kind: "host", Event: "heartbeat"}})
	f.settings.BudgetTokens = 600000
	shown := f.sameButMedia(f.build().History)
	if !shown[request] || shown[view] {
		t.Fatalf("shown %v", shown)
	}
}

// Every image of a batch the model has not seen yet is sent, whatever their
// number, and an exchange leaves whole.
func TestResidentShowsAWholeUnseenBatch(t *testing.T) {
	f := newMediaFixture(t)
	f.owner("Look.", nil)
	old := f.add(shot(t, 0, screens(t, 0, 1000))...)[2]
	var calls, results []store.Message
	for n := range 10 {
		rows := shot(t, n+1, screens(t, n+1, 1000, 1000))
		calls, results = append(calls, rows[1]), append(results, rows[2])
	}
	ids := f.add(append(calls, results...)...)
	shown := f.sameButMedia(f.build().History)
	if len(shown) != 10 || shown[old] || !shown[ids[10]] {
		t.Fatalf("shown %v", shown)
	}
}

// On a small window the images take a bounded share, so text still fits; a
// model without a known image price does not fold text for them either.
func TestResidentImagesOnASmallWindow(t *testing.T) {
	f := newMediaFixture(t)
	f.cfg.Model, f.cfg.ContextTokens = "fixture/unpriced", 128000
	f.settings = store.DefaultResidentSettings()
	f.settings.BudgetTokens, f.settings.TailTokens = 90000, 40000
	f.backlog(60000)
	for n := range 20 {
		f.add(shot(t, n, screens(t, n, 200000))...)
		a := f.build()
		if b := a.Manifest.Budget; b.MediaTokens > b.InputLimit/8 || f.folds.calls() != 0 {
			t.Fatalf("step %d: %d fold calls, %+v", n, f.folds.calls(), b)
		}
		f.accept(a, a.Manifest.Budget.Level()*2/3)
	}
}

// Switching the model prices the same history anew and stays consistent with
// a restart; pages of video and audio leave like other tool media, named as
// what they are.
func TestResidentMixedMediaAcrossModels(t *testing.T) {
	f := newMediaFixture(t)
	f.owner("Watch the clip.", screens(t, 1, 5000))
	page := func(n int) store.Message {
		text := fmt.Sprintf(`{"stdout":"","media":{"kind":"video","source_ref":"sediment://file_clip","frame_timestamps":[%d,%d.5,%d]}}`, n, n, n+1)
		return store.Message{Role: "tool", ToolCallID: fmt.Sprint("v", n), ToolName: "python_repl", Text: text, Images: screens(t, n, 4000, 4000, 4000), Audio: audioField(wavFixture(1<<20, 0))}
	}
	var ids []int64
	for n := range 6 {
		ids = append(ids, f.add(store.Message{Role: "assistant", ToolCallID: fmt.Sprint("v", n), ToolName: "python_repl", Arguments: `{"code":"view()"}`}, page(n))[1])
	}
	for _, model := range []string{"openai-codex/gpt-6.3-astra", "anthropic/claude-opus-5-6", "openai-codex/gpt-6.3-astra"} {
		f.cfg.Model = model
		a := f.build()
		f.accept(a, a.Manifest.Budget.Level())
		shown := f.sameButMedia(a.History)
		if shown[ids[0]] || !shown[ids[5]] || f.folds.calls() != 0 {
			t.Fatalf("%s: shown %v", model, shown)
		}
		first := a.History[2]
		if len(first.Audio) != 0 || !strings.Contains(first.Text, "3 video frame(s) of") || !strings.Contains(first.Text, "source_ref") || !strings.Contains(first.Text, "The audio of") {
			t.Fatalf("label %q", first.Text)
		}
		f.open()
		if again := f.build(); !bytes.Equal(wire(again), wire(a)) {
			t.Fatalf("%s: a restart changed the request", model)
		}
	}
}

// One long history decides the same however the builds that accepted it were
// cut, and never leaves out media that must be sent.
func TestResidentMediaChoiceContinuesARecord(t *testing.T) {
	cfg, err := normalizeConfig(Config{Model: "fixture/m", ContextTokens: 400000})
	if err != nil {
		t.Fatal(err)
	}
	limit, _, _ := thresholds(cfg)
	for seed := range 3 {
		r := rand.New(rand.NewSource(int64(seed)))
		var rows []store.Message
		for n := range 60 {
			size := func() int { return 1 + r.Intn(1<<20) }
			switch r.Intn(4) {
			case 0:
				rows = append(rows, store.Message{Role: "user", Text: "x", Images: imagesJSON('a', size(), size()), Source: store.Source{Kind: "owner"}})
			case 1:
				rows = append(rows, store.Message{Role: "user", Text: "event", Source: store.Source{Kind: "host", Event: "e"}})
			default:
				rows = append(rows, shot(t, n, imagesJSON('b', size()))...)
			}
		}
		numbered(rows)
		x := &residentIndex{limit: limit, pending: map[string]bool{}}
		var s mediaState
		for i := range rows {
			if err := x.add(rows[i:i+1], cfg); err != nil {
				t.Fatal(err)
			}
			v := x.view(s)
			if again := x.view(mediaState{}); !reflect.DeepEqual(v, again) {
				t.Fatalf("seed %d row %d: continued %v, from history %v", seed, i, v, again)
			}
			live := map[int]bool{}
			for _, n := range v.live {
				live[n] = true
			}
			for n, row := range x.rows {
				if row.hasMedia() && v.required(n) && !live[n] {
					t.Fatalf("seed %d row %d: [m%d] must be sent", seed, i, row.id)
				}
			}
			v.recent(0)
			if v.over() && rows[i].Role == "user" {
				t.Fatalf("seed %d row %d: an input left the excess", seed, i)
			}
			if r.Intn(3) == 0 && !v.over() {
				s = x.view(s).state()
			}
		}
	}
}

// The configured budget covers the whole request: images nobody must see get
// what the text leaves, and never push text out. When text alone fills it, only
// a small allowance stays beside the required ones, and the price of images
// that left is gone from the next estimates.
func TestResidentOptionalImagesUseWhatTextLeaves(t *testing.T) {
	for _, c := range []struct{ text, usage, budget int }{{200000, 195000, 400000}, {380000, 372000, 400000}, {380000, 372000, 380000}} {
		t.Run(fmt.Sprintf("%d of %d", c.usage, c.budget), func(t *testing.T) {
			f := newMediaFixture(t)
			f.backlog(c.text)
			f.owner("Polish the interface.", nil)
			f.accept(f.build(), c.usage)
			f.settings.BudgetTokens = c.budget
			if n := f.folds.calls(); n != 0 {
				t.Fatalf("the text alone made %d fold calls", n)
			}
			entries, misses, last := map[[32]byte]bool{}, 0, 0
			for n := range 40 {
				view := f.add(shot(t, n, screens(t, n, 20000))...)[2]
				a := f.build()
				b := a.Manifest.Budget
				one := f.m.indexes[f.id].rows[len(f.m.indexes[f.id].rows)-1].media
				text := c.usage + 120*(n+1)
				if shown := f.sameButMedia(a.History); !shown[view] || f.folds.calls() != 0 {
					t.Fatalf("step %d: shown %v, %d fold calls", n, shown[view], f.folds.calls())
				}
				if room := max(f.settings.BudgetTokens-text, f.settings.BudgetTokens/optionalShare+one); b.MediaTokens > room {
					t.Fatalf("step %d: %d image tokens beside %d of text, room %d", n, b.MediaTokens, text, room)
				}
				if b.EstimateBasis != "usage" || b.Level() > text+last+one+1000 {
					t.Fatalf("step %d: old images stay in the price: %+v, text %d", n, b, text)
				}
				last = b.MediaTokens
				parts := blocks(a)
				if n > 0 && cachedBlocks(parts, entries) == 0 {
					misses++
				}
				entries[parts[len(parts)-1]] = true
				f.accept(a, text+b.MediaTokens)
			}
			t.Logf("text %d: %d of 39 steps out of the cache's reach", c.usage, misses)
		})
	}
}

// A message that arrives between a tool result and the model's next look does
// not take the view away; if both cannot be sent, the label says so and names
// the way back. Hidden images are not even read.
func TestResidentInputBeforeTheFirstLookKeepsTheView(t *testing.T) {
	f := newMediaFixture(t)
	f.owner("Check it.", nil)
	view := f.add(shot(t, 1, screens(t, 1, 3<<20))...)[2]
	first := f.owner("Also this.", screens(t, 2, 4<<20))
	second := f.owner("And this.", screens(t, 3, 4<<20))
	shown := f.sameButMedia(f.build().History)
	if !shown[view] || !shown[first] || !shown[second] {
		t.Fatalf("shown %v", shown)
	}
	third := f.owner("One more.", screens(t, 4, 4<<20, 4<<20))
	a := f.build()
	if shown = f.sameButMedia(a.History); !shown[third] || !strings.Contains(a.History[3].Text, "Do not describe any you have not seen") || shown[view] {
		t.Fatalf("shown %v: %q", shown, a.History[3].Text)
	}
	rows, err := f.db.TimedRangeWithout(context.Background(), f.id, 0, third, []int64{view})
	if err != nil || len(rows) != 7 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for _, m := range rows {
		if want := m.ID != view && m.Role == "user" && m.ID != 1; (len(m.Images) > 0) != want || m.Text == "" && m.Arguments == "" {
			t.Fatalf("[m%d]: %d image bytes", m.ID, len(m.Images))
		}
	}
}

// WAV reaches a request only as a tool result. Once a newer view replaces it,
// the label names the way to hear it again, and what the owner said or sent
// stays word for word: a spoken message is text, a sent file is its path.
func TestResidentHiddenAudioNamesTheWayBack(t *testing.T) {
	f := newMediaFixture(t)
	spoken := f.add(store.Message{Role: "user", Text: "Do not ship before Friday.", Source: store.Source{Kind: "owner", Via: "voice"}})[0]
	sent := f.owner("Listen.\n[file] /inbox/note.wav", nil)
	heard := f.add(
		store.Message{Role: "assistant", ToolCallID: "a", ToolName: "python_repl", Arguments: `{"code":"stead.audio.attach('/inbox/note.wav')"}`},
		store.Message{Role: "tool", ToolCallID: "a", ToolName: "python_repl", Text: `{"media":{"kind":"audio"}}`, Audio: audioField(wavFixture(1<<20, 0))})[1]
	row := func(a Assembly, id int64) store.Message {
		for _, m := range a.History {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("[m%d] is missing", id)
		return store.Message{}
	}
	if m := row(f.build(), heard); len(m.Audio) == 0 {
		t.Fatal("the model never heard the file")
	}
	for n := range 20 {
		f.add(shot(t, n, screens(t, n, 200000))...)
	}
	a := f.build()
	if m := row(a, heard); len(m.Audio) != 0 || !strings.Contains(m.Text, "stead.audio.attach") || strings.Contains(m.Text, "recall.image") {
		t.Fatalf("audio %d bytes, label %q", len(m.Audio), m.Text)
	}
	if !strings.HasPrefix(row(a, spoken).Text, "Do not ship before Friday.") || !strings.Contains(row(a, sent).Text, "/inbox/note.wav") {
		t.Fatal("the owner's words changed")
	}
}

// With one accepted layout, a warm index and one rebuilt after a restart send
// the same request, record the same choice and price it the same, near the
// budget and when some drafts are never accepted.
func TestResidentMediaChoiceDoesNotDependOnTheIndex(t *testing.T) {
	for seed := range 2 {
		r := rand.New(rand.NewSource(int64(seed)))
		f := newMediaFixture(t)
		f.backlog(60000)
		f.owner("Go.", nil)
		f.accept(f.build(), 60000)
		f.settings.BudgetTokens, f.settings.TailTokens = 61000+seed*4000, 30000
		for n := range 20 {
			if r.Intn(5) == 0 {
				f.owner("And this.", screens(t, 100+n, 1+r.Intn(1<<18)))
			}
			f.add(shot(t, n, screens(t, n, 1+r.Intn(1<<18)))...)
			warm := f.build()
			cold, err := f.manager().BuildStep(context.Background(), f.id, "base", f.settings)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(wire(warm), wire(cold)) || !bytes.Equal(warm.Accept[mediaKey(f.id)], cold.Accept[mediaKey(f.id)]) || warm.Manifest.Budget != cold.Manifest.Budget {
				t.Fatalf("seed %d step %d: a rebuilt index changed the request", seed, n)
			}
			if r.Intn(3) > 0 {
				f.accept(warm, warm.Manifest.Budget.Level())
			}
		}
	}
}

// Once answered, the latest view folds with its exchange; before that, no
// amount of later text takes it away.
func TestResidentLatestViewFoldsOnlyOnceAnswered(t *testing.T) {
	for _, answered := range []bool{false, true} {
		f := newMediaFixture(t)
		f.settings.BudgetTokens, f.settings.TailTokens = 18000, 6000
		f.backlog(5000)
		f.owner("look", nil)
		view := f.add(shot(t, 1, screens(t, 1, 10000))...)[2]
		event := store.Message{Role: "user", Text: strings.Repeat("e", 1470), Source: store.Source{Kind: "host", Event: "e"}}
		if answered {
			f.add(store.Message{Role: "assistant", Text: "seen"})
			f.backlog(30000)
		} else {
			for range 25 {
				f.add(event)
			}
		}
		a := f.build()
		shown := false
		for _, m := range a.History {
			shown = shown || m.ID == view && len(m.Images) > 0
		}
		if shown == answered || answered && len(a.Manifest.Folds) == 0 {
			t.Fatalf("answered %v: shown %v, folds %v", answered, shown, a.Manifest.Folds)
		}
	}
}

// An image that is sent costs no label: at the exact budget of its text it
// folds nothing.
func TestResidentSentImageCostsNoLabel(t *testing.T) {
	f := newMediaFixture(t)
	f.settings.TailTokens = 6000
	f.backlog(18000)
	f.owner("look", nil)
	f.add(shot(t, 1, screens(t, 1, 10000))...)
	b := f.build().Manifest.Budget
	f.settings.BudgetTokens = b.Level() - b.MediaTokens + 60
	if a := f.build(); len(a.Manifest.Folds) != 0 || f.folds.calls() != 0 {
		t.Fatalf("folds %v, %d calls", a.Manifest.Folds, f.folds.calls())
	}
}

// Near the model's limit optional images leave rather than fail the step.
func TestResidentOptionalImagesLeaveAtTheHardLimit(t *testing.T) {
	f := newMediaFixture(t)
	f.cfg.Model, f.cfg.ContextTokens = "fixture/unpriced", 128000
	f.settings.TailTokens, f.settings.BudgetTokens = 50000, 115712
	f.backlog(93000)
	f.owner("look", nil)
	f.add(shot(t, 0, screens(t, 0, 10000))...)
	f.add(shot(t, 1, screens(t, 1, 10000, 10000))...)
	f.accept(f.build(), 95000)
	f.backlog(13000)
	f.owner("new", nil)
	f.add(shot(t, 2, screens(t, 2, 10000))...)
	view := f.add(shot(t, 3, screens(t, 3, 10000))...)[2]
	a := f.build()
	if shown := f.sameButMedia(a.History); !shown[view] || f.folds.calls() != 0 || a.Manifest.Budget.Level() > a.Manifest.Budget.InputLimit {
		t.Fatalf("shown %v, %d calls, %+v", shown, f.folds.calls(), a.Manifest.Budget)
	}
}

// A request the provider found too long is retried without optional images
// before any text folds, and fails when nothing is left to drop.
func TestResidentOverflowDropsOptionalImagesFirst(t *testing.T) {
	f := newMediaFixture(t)
	f.owner("look", nil)
	f.add(shot(t, 1, screens(t, 1, 10000))...)
	view := f.add(shot(t, 2, screens(t, 2, 10000))...)[2]
	cost := func(a Assembly) int { return a.Manifest.Budget.Level() }
	first := f.build()
	retry, err := f.m.BuildOverflowStep(context.Background(), f.id, "base", f.settings, cost(first))
	if err != nil {
		t.Fatal(err)
	}
	if shown := f.sameButMedia(retry.History); len(shown) != 1 || !shown[view] || cost(retry) >= cost(first) || f.folds.calls() != 0 {
		t.Fatalf("shown %v, cost %d after %d", shown, cost(retry), cost(first))
	}
	if _, err = f.m.BuildOverflowStep(context.Background(), f.id, "base", f.settings, cost(retry)); !errors.Is(err, ErrBudget) {
		t.Fatalf("nothing left to drop: %v", err)
	}
}

// The windows apply again when an answer or a new request ends what had to be
// sent, and when another model prices the same images higher.
func TestResidentWindowsApplyWhenRequirementsChange(t *testing.T) {
	f := newMediaFixture(t)
	f.owner("look", screens(t, 1, 5<<20, 5<<20))
	f.accept(f.build(), 5000)
	f.add(store.Message{Role: "assistant", Text: "seen"})
	f.owner("new", nil)
	if b := f.build().Manifest.Budget; b.ImageBytes > 8<<20 {
		t.Fatalf("%d attachment bytes", b.ImageBytes)
	}

	f = newMediaFixture(t)
	f.owner("look", nil)
	for n := range 3 {
		f.add(shot(t, n, screens(t, n, 20000, 20000))...)
	}
	f.accept(f.build(), 5000)
	f.add(store.Message{Role: "assistant", Text: "seen"})
	f.owner("new", nil)
	f.cfg.Model, f.cfg.ContextTokens = "fixture/unpriced", 128000
	if b := f.build().Manifest.Budget; b.MediaTokens > b.InputLimit/8 {
		t.Fatalf("%+v", b)
	}
}

func TestResidentWithoutMessagesBuilds(t *testing.T) {
	f := newMediaFixture(t)
	if a := f.build(); len(a.History) != 0 {
		t.Fatalf("%d rows", len(a.History))
	}
}

// The latest view after its answer. In the recent window it must be sent, even
// over the budget. Once its exchange is not shown verbatim it is not sent and
// reserves nothing; the original stays within reach of recall.image.
func TestResidentAnsweredViewReservesRoomOnlyWhileVerbatim(t *testing.T) {
	f := newMediaFixture(t)
	f.settings.TailTokens = 6000
	f.backlog(5000)
	f.owner("look", nil)
	images := screens(t, 1, 10000)
	view := f.add(shot(t, 1, images)...)[2]
	f.add(store.Message{Role: "assistant", Text: "seen"})
	reserved := func() int {
		t.Helper()
		ctx := context.Background()
		cfg, _, err := f.m.request(ctx, f.id)
		if err != nil {
			t.Fatal(err)
		}
		last, err := f.m.loadProjection(ctx, f.id)
		if err != nil {
			t.Fatal(err)
		}
		c, err := f.m.choice(ctx, f.id, "base", cfg, f.settings, last)
		if err != nil {
			t.Fatal(err)
		}
		if n := c.view.load(c.view.required).tokens; n != c.index.limit-c.limit {
			t.Fatalf("%d required tokens, %d reserved", n, c.index.limit-c.limit)
		}
		return c.index.limit - c.limit
	}
	sent := func(a Assembly) (shown, verbatim bool) {
		for _, m := range a.History {
			if m.ID == view {
				return len(m.Images) > 0, true
			}
		}
		return false, false
	}

	b := f.build().Manifest.Budget
	f.settings.BudgetTokens = b.Level() - b.MediaTokens + 100
	f.settings.TailTokens = f.settings.BudgetTokens - 200
	a := f.build()
	if shown, _ := sent(a); !shown || reserved() != b.MediaTokens || a.Manifest.Budget.Level() <= f.settings.BudgetTokens {
		t.Fatalf("in the window: shown %v, %d reserved of %d", shown, reserved(), b.MediaTokens)
	}
	f.accept(a, a.Manifest.Budget.Level())

	f.settings.BudgetTokens, f.settings.TailTokens = 18000, 6000
	f.backlog(30000)
	a = f.build()
	if shown, verbatim := sent(a); shown || verbatim || a.Manifest.Budget.MediaTokens != 0 || reserved() != 0 {
		t.Fatalf("folded: shown %v, verbatim %v, %d reserved, %+v", shown, verbatim, reserved(), a.Manifest.Budget)
	}
	f.accept(a, a.Manifest.Budget.Level())
	f.open()
	if n := reserved(); n != 0 {
		t.Fatalf("a restart reserves %d again", n)
	}
	original, err := f.db.RecallMedia(context.Background(), f.id, view)
	if err != nil || !bytes.Equal(original.Images, images) {
		t.Fatalf("the original is out of reach: %v", err)
	}
}

// The recent window can grow back over an answered view that left as optional:
// it is sent and paid for again, also after a restart. A view that left because
// the required media did not fit together stays out until they do.
func TestResidentViewReturnsWithAWiderWindow(t *testing.T) {
	f := newMediaFixture(t)
	f.settings.TailTokens = 400
	f.owner("look", nil)
	view := f.add(shot(t, 1, screens(t, 1, 10000, 10000))...)[2]
	f.add(store.Message{Role: "assistant", Text: "seen"})
	f.backlog(3000)
	full := f.build().Manifest.Budget
	f.settings.BudgetTokens = full.Level() - full.MediaTokens + 200
	a := f.build()
	if shown := f.sameButMedia(a.History); shown[view] || len(a.Manifest.Folds) != 0 {
		t.Fatalf("the view did not leave as optional: %v, folds %v", shown, a.Manifest.Folds)
	}
	f.accept(a, a.Manifest.Budget.Level())
	f.settings.BudgetTokens, f.settings.TailTokens = 9000, 7000
	f.owner("again", nil)
	before := a.Manifest.Budget
	for range 2 {
		a = f.build()
		b := a.Manifest.Budget
		if shown := f.sameButMedia(a.History); !shown[view] || b.MediaTokens == 0 || b.EstimateBasis != "usage" || b.Level() < before.Level()+b.MediaTokens {
			t.Fatalf("shown %v, %+v after %+v", shown, b, before)
		}
		f.open()
	}

	x := &residentIndex{limit: 800000, rows: []sourceMetric{{id: 1, input: true, request: true, decoded: 10 << 20}, {id: 2}, {id: 3, tool: true, decoded: 3 << 20, cut: 1}, {id: 4, input: true}}}
	v := x.view(mediaState{})
	for range 3 {
		v.recent(0)
		if got := v.state().Live; !reflect.DeepEqual(got, []int64{1}) {
			t.Fatalf("live %v", got)
		}
		v = x.view(v.state())
	}
	x.rows = append(x.rows, sourceMetric{id: 5}, sourceMetric{id: 6, input: true, request: true})
	v = x.view(v.state())
	if v.recent(0); v.over() || !reflect.DeepEqual(v.state().Live, []int64{3}) {
		t.Fatalf("after the conflict: live %v", v.state().Live)
	}
}

// A view that returns is paid for in full even when another image leaves in the
// same step: the last report covered the one, not the other. Past the model's
// limit the step then gives way instead of underestimating.
func TestResidentReturnedViewIsNotCreditedForARemoval(t *testing.T) {
	for _, window := range []int{40000, 20488} {
		f := newMediaFixture(t)
		f.cfg.ContextTokens, f.cfg.SummaryBytes = window, 1000
		f.settings.BudgetTokens, f.settings.TailTokens = 8000, 400
		photo := f.owner("look", screens(t, 0, 10000))
		view := f.add(shot(t, 1, screens(t, 1, 10000, 10000))...)[2]
		f.add(store.Message{Role: "assistant", Text: "seen"})
		f.backlog(5000)
		f.owner("continue", nil)
		a := f.build()
		if !reflect.DeepEqual(a.media.Live, []int64{photo}) || len(a.Manifest.Folds) != 0 {
			t.Fatalf("window %d: first live %v, folds %v", window, a.media.Live, a.Manifest.Folds)
		}
		// The report is below the text estimate, so it explains no image.
		const prompt = 5000
		f.accept(a, prompt)
		f.add(store.Message{Role: "assistant", Text: "fine"})
		f.owner("continue", nil)
		f.open()
		f.settings.TailTokens = 7000
		b := f.build()
		budget := b.Manifest.Budget
		// What the report did not cover is added; the photo it did cover is not.
		added := budget.MediaTokens
		if slices.Contains(b.media.Live, photo) {
			added -= a.Manifest.Budget.MediaTokens
		}
		if budget.EstimateBasis != "usage" || budget.Level() < prompt+added || budget.Level() > budget.InputLimit {
			t.Fatalf("window %d: live %v, %+v", window, b.media.Live, budget)
		}
		if window == 40000 && !reflect.DeepEqual(b.media.Live, []int64{view}) {
			t.Fatalf("the case returns no view: live %v", b.media.Live)
		}
		t.Logf("window %d: live %v, folds %v, level %d of %d", window, b.media.Live, b.Manifest.Folds, budget.Level(), budget.InputLimit)
	}
}
