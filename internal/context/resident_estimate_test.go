package context

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/context/resolution"
	"github.com/nickspopov/stead/internal/store"
)

// seen is what a request carried, counted from its rows alone: the text bytes
// and media tokens of each message, a fold's two rows under its negative ID.
type seen struct {
	text, media int
	rows, price map[int64]int
}

func observe(a Assembly, image int) seen {
	o := seen{text: len(a.System), rows: map[int64]int{}, price: map[int64]int{}}
	folds := 0
	for _, m := range a.History {
		id := m.ID
		if id == 0 {
			id = -a.Manifest.Folds[folds/2]
			folds++
		}
		n := len(m.Text) + len(m.Arguments) + 16
		o.rows[id] += n
		o.text += n
		var images []json.RawMessage
		_ = json.Unmarshal(m.Images, &images)
		p := len(images) * image
		if len(m.Audio) > 0 {
			p += audioTokensPerSecond // the fixtures last one second
		}
		if p > 0 {
			o.price[id] = p
			o.media += p
		}
	}
	return o
}

// floor is the least a request may be estimated at after one the provider
// reported as prompt: the report, plus all that is new, less the full price of
// text that left and what the report can have charged for media that left. A
// row that stays but shrinks earns nothing.
func floor(old, now seen, prompt, system int) int {
	growth, saved, added, gone := 0, 0, 0, 0
	for id, n := range now.rows {
		growth += max(0, n-old.rows[id])
	}
	for id, n := range old.rows {
		if now.rows[id] == 0 {
			saved += (n + 2) / 3
		}
	}
	for id, n := range now.price {
		if old.price[id] == 0 {
			added += n
		}
	}
	for id, n := range old.price {
		if now.price[id] == 0 {
			gone += n
		}
	}
	return prompt + system + added - min(gone, max(0, prompt-old.text/3)) - saved + (growth+2)/3
}

func newEstimateFixture(t *testing.T) *mediaFixture {
	f := newMediaFixture(t)
	f.cfg.Model, f.cfg.ImageTokens, f.cfg.SummaryBytes, f.cfg.ContextTokens = "fixture/a", 1200, 1000, 40000
	f.settings.BudgetTokens, f.settings.TailTokens = 22000, 1800
	return f
}

// The estimate that guards the model's limit is never below the last report
// plus what it did not cover, however media and text come, leave, return and
// swap in one step; a later report without them ends their price.
func TestResidentEstimateNeverUndercountsTheLastReport(t *testing.T) {
	ctx := context.Background()
	bases, swaps, retries := map[string]int{}, 0, 0
	for seed := range 12 {
		r := rand.New(rand.NewSource(int64(197 + seed)))
		f := newEstimateFixture(t)
		f.backlog(5000)
		var old seen
		var prior Assembly
		var model string
		prompt, price, system, oldSystem := 0, 0, "base", ""
		for j := range 20 {
			switch j {
			case 4, 13:
				f.open()
			case 5:
				f.cfg.Model = "fixture/b"
			case 7:
				f.cfg.Model = "fixture/a"
			case 10:
				f.cfg.ImageTokens = 600
			case 15:
				f.cfg.ImageTokens = 1200
			}
			if j%5 == 3 {
				system = string(rune('A'+r.Intn(20))) + system
			}
			f.settings.BudgetTokens, f.settings.TailTokens = []int{10000, 16000, 22000, 28000}[r.Intn(4)], []int{400, 1500, 6500}[r.Intn(3)]
			if j < 3 {
				f.settings.BudgetTokens, f.settings.TailTokens = 25000, 3000
			}
			if j > 0 {
				f.add(store.Message{Role: "assistant", Text: "seen"})
			}
			if j > 2 && r.Intn(2) == 0 {
				f.backlog(1000 * (1 + r.Intn(3)))
			}
			photo := imagesJSON('k', 45)
			if j > 1 && r.Intn(3) != 0 {
				photo = nil
			}
			f.owner(strings.Repeat("w", 20+r.Intn(160)), photo)
			if j > 1 && r.Intn(4) != 0 {
				for n := range 1 + r.Intn(3) {
					rows := shot(t, 10*j+n, nil)
					switch r.Intn(4) {
					case 0:
						rows[2].Images = imagesJSON('a', 32)
					case 1:
						rows[2].Images = imagesJSON('a', 32, 55)
					case 2:
						rows[2].Audio = audioField(wavFixture(320, 0))
					case 3:
						rows[2].Images, rows[2].Audio = imagesJSON('a', 32, 55, 77), audioField(wavFixture(320, 0))
						rows[2].Text = `{"media":{"kind":"video","source_ref":"sediment://file_clip","frame_timestamps":[1,2,3]}}`
					}
					f.add(rows...)
				}
			}
			a, err := f.m.BuildStep(ctx, f.id, system, f.settings)
			if err != nil {
				continue // the protected windows alone are over the limit
			}
			b, now := a.Manifest.Budget, observe(a, f.cfg.ImageTokens)
			bases[b.EstimateBasis]++
			if now.media != b.MediaTokens || now.text+now.media != b.ByteInputTokens || b.Level() > b.InputLimit {
				t.Fatalf("seed %d step %d: %+v for %d of text and %d of media", seed, j, b, now.text, now.media)
			}
			known := prompt > 0 && model == f.cfg.Model && (price == f.cfg.ImageTokens || observe(prior, f.cfg.ImageTokens).media == old.media)
			extra := len(system) - len(oldSystem)
			if known {
				least := floor(old, now, prompt, extra)
				// Below it only when no layout fits otherwise (spreadSurplus).
				if b.Level() < least && least <= b.InputLimit || b.EstimateBasis == "usage" && b.Level() != least || b.EstimateBasis == "bytes" {
					t.Fatalf("seed %d step %d: %s estimate %d, at least %d", seed, j, b.EstimateBasis, b.Level(), least)
				}
				in, out := 0, 0
				for id := range now.price {
					if old.price[id] == 0 {
						in++
					}
				}
				for id := range old.price {
					if now.price[id] == 0 {
						out++
					}
				}
				if in > 0 && out > 0 {
					swaps++
				}
			} else if b.EstimateBasis != "bytes" || b.Level() != now.text/3+now.media {
				t.Fatalf("seed %d step %d: %+v without a usable report", seed, j, b)
			}
			if j%5 == 4 {
				if d, err := f.m.BuildOverflowStep(ctx, f.id, system, f.settings, b.Level()); err == nil {
					retries++
					if d.Manifest.Budget.Level() >= b.Level() || known && d.Manifest.Budget.Level() < floor(old, observe(d, f.cfg.ImageTokens), prompt, extra) && floor(old, observe(d, f.cfg.ImageTokens), prompt, extra) < b.Level() {
						t.Fatalf("seed %d step %d: retry at %d after %d", seed, j, d.Manifest.Budget.Level(), b.Level())
					}
				}
			}
			if j > 2 && r.Intn(5) == 0 {
				continue // a draft that was never accepted
			}
			// Reports from none, below, at and above the text, with and without media.
			prompt = []int{0, now.text / 3, now.text * 8 / 30, now.text/3 + now.media + 200, now.text/3 + now.media/2}[r.Intn(5)]
			if j < 2 {
				prompt = now.text/3 + now.media
			}
			if prompt > b.InputLimit {
				prompt = 0
			}
			if j == seed%2 {
				delete(a.Accept, mediaKey(f.id)) // as an older release accepts it
			}
			f.accept(a, prompt)
			old, prior, model, price, oldSystem = now, a, f.cfg.Model, f.cfg.ImageTokens, system
		}
	}
	if bases["usage"] < 50 || bases["calibrated"] < 10 || bases["bytes"] < 50 || swaps < 10 || retries < 10 {
		t.Fatalf("the sequences cover too little: %v, %d swaps, %d retries", bases, swaps, retries)
	}
}

// Images the report did not charge earn no room: text that seemed to fit by the
// expected price is selected again by the safe one, and a fold makes it fit.
func TestResidentSelectsAgainWhenTheSafePriceIsOverTheLimit(t *testing.T) {
	for _, words := range []int{0, 9000} {
		f := newEstimateFixture(t)
		f.settings.BudgetTokens = 26000
		f.backlog(15000)
		f.owner("look", screens(t, 0, 10000, 10000, 10000, 10000, 10000))
		a := f.build()
		old := observe(a, 1200)
		prompt := old.text / 3
		f.accept(a, prompt)
		f.add(store.Message{Role: "assistant", Text: "fine"})
		if words == 0 {
			f.backlog(7000)
		}
		f.owner("next "+strings.Repeat("q", words), nil)
		f.open()
		f.settings.BudgetTokens, f.cfg.ContextTokens = 16000, 12288+16500
		b := f.build()
		if level, least := b.Manifest.Budget.Level(), floor(old, observe(b, 1200), prompt, 0); len(b.Manifest.Folds) == 0 || level < least || level > 16500 {
			t.Fatalf("words %d: folds %v, level %d, at least %d", words, b.Manifest.Folds, level, least)
		}
	}
}

// A label that vanishes when its images return does not pay for new text.
func TestResidentVanishedLabelDoesNotHideGrowth(t *testing.T) {
	f := newEstimateFixture(t)
	f.settings.BudgetTokens, f.settings.TailTokens = 8000, 400
	f.owner("look", nil)
	view := f.add(shot(t, 1, screens(t, 0, 10000, 10000))...)[2]
	f.add(store.Message{Role: "assistant", Text: "seen"})
	f.backlog(5000)
	f.owner("continue", nil)
	a := f.build()
	const prompt = 5800
	f.accept(a, prompt)
	f.add(store.Message{Role: "assistant", Text: "fine"})
	f.owner("continue", nil)
	f.settings.TailTokens = 7000
	b := f.build()
	if len(a.media.Live) != 0 || !slices.Contains(b.media.Live, view) || b.Manifest.Budget.Level() != floor(observe(a, 1200), observe(b, 1200), prompt, 0) {
		t.Fatalf("live %v then %v, %+v", a.media.Live, b.media.Live, b.Manifest.Budget)
	}
	f.cfg.ContextTokens = 12288 + b.Manifest.Budget.Level() - 1
	if c, err := f.m.BuildStep(context.Background(), f.id, "base", f.settings); err == nil && c.Manifest.Budget.Level() > c.Manifest.Budget.InputLimit {
		t.Fatalf("over the limit: %+v", c.Manifest.Budget)
	}
}

// A report far above the estimates must not end the conversation: when the
// window then shrinks and nothing fits with the surplus kept fixed, folded text
// takes its part of the surplus along, and the next report starts afresh.
func TestResidentLargeReportDoesNotBlockLaterRuns(t *testing.T) {
	f := newEstimateFixture(t)
	f.cfg.ContextTokens = 200000
	f.settings.BudgetTokens, f.settings.TailTokens = 26000, 1500
	f.backlog(20000)
	f.owner("go", nil)
	a := f.build()
	text := a.Manifest.Budget.Level()
	f.accept(a, 3*text)
	f.cfg.ContextTokens = 40000
	for n := range 6 {
		f.add(store.Message{Role: "assistant", Text: "ok"})
		f.owner("more", nil)
		f.open()
		b := f.build()
		if g := b.Manifest.Budget; len(b.Manifest.Folds) == 0 || g.Level() > g.InputLimit {
			t.Fatalf("step %d: folds %v, %+v", n, b.Manifest.Folds, g)
		}
		f.accept(b, b.Manifest.Budget.ByteInputTokens)
	}
}

// Every report replaces the one before it. Over many steps in which images come
// and go the estimate stays about one step from what the provider counts, for
// text denser and thinner than estimated.
func TestResidentEstimateDoesNotAccumulate(t *testing.T) {
	for _, percent := range []int{60, 100, 150} {
		f := newEstimateFixture(t)
		f.settings.BudgetTokens, f.settings.TailTokens = 25000, 3000
		f.backlog(8000)
		f.owner("go", nil)
		count := func(a Assembly) int {
			o := observe(a, 1200)
			return 1500 + o.text/3*percent/100 + o.media/2 // tools, text, cheaper images
		}
		a := f.build()
		f.accept(a, count(a))
		worst := 0
		for n := range 60 {
			f.add(shot(t, n, imagesJSON('a', 30, 40))...)
			b := f.build()
			real := count(b)
			if b.Manifest.Budget.EstimateBasis == "usage" {
				worst = max(worst, b.Manifest.Budget.Level()-real, real-b.Manifest.Budget.Level())
			}
			f.accept(b, real)
		}
		// One step brings 2400 tokens of images at the full estimate.
		if worst > 3000 {
			t.Fatalf("%d%%: %d tokens off", percent, worst)
		}
		f.add(store.Message{Role: "assistant", Text: "done"})
		c := f.build()
		if off := c.Manifest.Budget.Level() - count(c); c.Manifest.Budget.EstimateBasis == "usage" && (off < -200 || off > 200) {
			t.Fatalf("%d%%: %d tokens off after a step without images", percent, off)
		}
		t.Logf("%d%%: at most %d tokens off in 60 steps", percent, worst)
	}
}

// The way out also works when most of the last request was folds: a merge takes
// along what its parts were charged.
func TestResidentLargeReportDoesNotBlockAFoldedHistory(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 95)
	settings := store.ResidentSettings{BudgetTokens: 20000, TailTokens: 1000, SegmentTokens: 3000, FoldTokens: 2500, MergeFanIn: 10}
	text := strings.Repeat("q", 2200)
	build := func(window int) (Assembly, error) {
		m := windowManager(t, s, window, func(context.Context, string) (string, error) { return text, nil })
		m.config.Model = "test/test"
		return m.BuildStep(ctx, id, "base", settings)
	}
	a, err := build(150000)
	if err != nil || len(a.Manifest.Folds) < 5 {
		t.Fatalf("folds %v, %v", a.Manifest.Folds, err)
	}
	if err = a.RecordResidentUsage(id, "test/test", 3*a.Manifest.Budget.Level()); err != nil {
		t.Fatal(err)
	}
	if err = s.PutStates(ctx, a.Accept); err != nil {
		t.Fatal(err)
	}
	text = "merged"
	for range 2 {
		if err = s.Append(ctx, id, store.Message{Role: "user", Text: "continue", Source: store.Source{Kind: "owner"}}); err != nil {
			t.Fatal(err)
		}
		b, err := build(18000)
		if err != nil || b.Manifest.Budget.Level() > b.Manifest.Budget.InputLimit {
			t.Fatalf("%+v, %v", b.Manifest.Budget, err)
		}
	}
}

// A fold its author wrote over the allowed size is not asked for again with
// other prices or a smaller recent window in the same build.
func TestResidentOversizedFoldIsNotRepeated(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 25)
	settings := store.ResidentSettings{BudgetTokens: 35000, TailTokens: 2200, SegmentTokens: 3000, FoldTokens: 500}
	calls := 0
	build := func(window int) (Assembly, error) {
		m := windowManager(t, s, window, func(context.Context, string) (string, error) { calls++; return strings.Repeat("q", 510), nil })
		m.config.Model = "test/test"
		return m.BuildStep(ctx, id, "base", settings)
	}
	a, err := build(150000)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.RecordResidentUsage(id, "test/test", 3*a.Manifest.Budget.Level()); err != nil {
		t.Fatal(err)
	}
	if err = s.PutStates(ctx, a.Accept); err != nil {
		t.Fatal(err)
	}
	settings.BudgetTokens = 18000
	for _, window := range []int{150000, 17000} {
		calls = 0
		if _, err = build(window); !errors.Is(err, ErrBudget) || calls != 1 {
			t.Fatalf("window %d: %d calls, %v", window, calls, err)
		}
	}
}

// A report that alone is over the limit goes straight to the way out instead of
// folding the whole history first.
func TestResidentLargeReportFoldsNoMoreThanNeeded(t *testing.T) {
	calls := map[bool]int{}
	for _, direct := range []bool{false, true} {
		ctx := context.Background()
		f := newEstimateFixture(t)
		f.settings.BudgetTokens, f.cfg.ContextTokens = 90000, 200000
		f.backlog(60000)
		f.owner("continue", nil)
		a := f.build()
		f.accept(a, 2*a.Manifest.Budget.Level())
		f.cfg.ContextTokens = 12288 + 55000
		f.owner("more", nil)
		if direct {
			p, err := f.m.loadProjection(ctx, f.id)
			if err != nil {
				t.Fatal(err)
			}
			cfg, author, err := f.m.request(ctx, f.id)
			if err != nil {
				t.Fatal(err)
			}
			w := writer{spread: true, m: f.m, id: f.id, cfg: cfg, summarize: author, settings: f.settings, base: "base"}
			if _, err = f.m.resolveResident(ctx, f.id, a.System, cfg, f.settings, p, &w, 0); err != nil {
				t.Fatal(err)
			}
		} else {
			f.build()
		}
		calls[direct] = f.folds.calls()
	}
	if calls[true] == 0 || calls[false] > calls[true] {
		t.Fatalf("%d fold calls, %d when the way out is taken at once", calls[false], calls[true])
	}
}

// At any budget and in preparation, a history with tool images makes the fold
// calls of the same history without them: neither a label nor an image in the
// opening moves a boundary.
func TestResidentImagesMoveNoFoldBoundary(t *testing.T) {
	for _, size := range []int{14000, 15000, 16000, 17000} {
		var calls [2]int
		for n, images := range []json.RawMessage{nil, screens(t, 1, 10000, 10000)} {
			f := newEstimateFixture(t)
			f.settings.TailTokens = 4000
			f.owner("x", nil)
			f.add(shot(t, 1, images)...)
			f.add(store.Message{Role: "assistant", Text: "fine"})
			f.backlog(size)
			f.owner("go", nil)
			f.prepare()
			calls[n] = f.folds.calls()
		}
		if calls[0] != calls[1] {
			t.Fatalf("backlog %d: %d background calls, %d with images", size, calls[0], calls[1])
		}
	}
	for spare := -60; spare <= 200; spare += 20 {
		var calls [2]int
		budget := 0
		for n, images := range []json.RawMessage{nil, screens(t, 1, 10000)} {
			f := newEstimateFixture(t)
			f.cfg.ImageTokens = 128
			f.backlog(15000)
			for k := range 6 {
				f.add(shot(t, k, images)...)
			}
			f.add(store.Message{Role: "assistant", Text: "fine"})
			if n == 0 {
				budget = f.build().Manifest.Budget.Level() + spare
			}
			f.settings.BudgetTokens = budget
			for range 2 {
				a := f.build()
				f.accept(a, a.Manifest.Budget.Level())
			}
			calls[n] = f.folds.calls()
		}
		if calls[0] != calls[1] {
			t.Fatalf("budget %+d: %d blocking calls, %d with images", spare, calls[0], calls[1])
		}
	}
}

// Folds that an earlier release started inside today's opening stay usable: the
// boundary is theirs, not one worked out from the prices of the current model.
func TestResidentKeepsAnEarlierOpening(t *testing.T) {
	x := &residentIndex{limit: 100000}
	for id := range int64(6) {
		x.rows = append(x.rows, sourceMetric{id: id + 1, window: 1500, groupStart: true})
	}
	x.rows[1].decoded = 1
	settings := store.DefaultResidentSettings()
	settings.TailTokens = 1000
	whole := Manifest{LayoutPolicy: residentLayoutPolicy, Resolution: &ResolutionState{}}
	for _, c := range []struct {
		folds []resolution.Summary
		last  Manifest
		want  int
	}{
		{nil, whole, 2},
		{[]resolution.Summary{{First: 1, Last: 1, Level: 1}}, whole, 1},
		{[]resolution.Summary{{First: 1, Last: 1, Level: 1}, {First: 2, Last: 4, Level: 1}}, Manifest{}, 1},
		{[]resolution.Summary{{First: 1, Last: 2, Level: 1}, {First: 3, Last: 4, Level: 1}}, whole, 2},
		{[]resolution.Summary{{First: 1, Last: 4, Level: 1}}, Manifest{}, 2}, // made before openings
		{[]resolution.Summary{{First: 1, Last: 4, Level: 1}}, whole, 0},      // shown from the first message
	} {
		x.folds = c.folds
		if head, _, _ := x.windows(settings, c.last); head != c.want {
			t.Fatalf("folds %+v: opening of %d rows, want %d", c.folds, head, c.want)
		}
	}
	x.rows[1].decoded = 0
	x.folds = []resolution.Summary{{First: 2, Last: 4, Level: 1}}
	if head, _, _ := x.windows(settings, Manifest{}); head != 2 {
		t.Fatalf("a text-only opening moved to %d rows", head)
	}
}

// An opening fold of an earlier release that ended before its image keeps its
// boundary under every image price: preparation goes on after it and the next
// folds can be selected.
func TestResidentContinuesAnEarlierOpeningAcrossModels(t *testing.T) {
	for _, price := range []int{4096, 128} {
		f := newEstimateFixture(t)
		f.cfg.ImageTokens, f.cfg.ContextTokens = price, 12288+8750
		f.settings.BudgetTokens, f.settings.TailTokens = 12000, 4000
		first := f.owner("look", nil)
		f.add(shot(t, 1, screens(t, 1, 10000))...)
		f.add(store.Message{Role: "assistant", Text: "fine"})
		f.backlog(26000)
		f.owner(strings.Repeat("q", 100), nil)
		if _, err := f.db.AddFold(context.Background(), store.SummaryRecord{ConversationID: f.id, FromID: first, ThroughID: first, Level: 1, CreatedNS: 1, Text: "opening"}, 1); err != nil {
			t.Fatal(err)
		}
		f.open()
		f.prepare()
		if a := f.build(); a.Manifest.Resolution.Head != first || len(a.Manifest.Folds) == 0 {
			t.Fatalf("price %d: opening through [m%d], folds %v", price, a.Manifest.Resolution.Head, a.Manifest.Folds)
		}
	}
}

// A request that fits the model's limit as it is calls no author, however close
// it is, and small media that cost less than their label are not dropped for it.
func TestResidentFoldsNothingThatFits(t *testing.T) {
	small := func(side int) json.RawMessage {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, side, side))); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(b.Bytes())}})
		return raw
	}
	for name, media := range map[string]store.Message{"small image": {Images: small(64)}, "image": {Images: small(600)}, "audio": {Audio: audioField(wavFixture(32000, 0))}} {
		for _, reported := range []int{0, 100, 60, 150} {
			f := newEstimateFixture(t)
			f.cfg.Model, f.cfg.ContextTokens = "openai-codex/gpt-6.3-astra", 100000
			f.settings.BudgetTokens, f.settings.TailTokens = 50000, 6000
			f.backlog(16000)
			f.owner("look", nil)
			for n := range 2 {
				rows := shot(t, n, media.Images)
				rows[2].Audio = media.Audio
				f.add(rows...)
			}
			a := f.build()
			f.accept(a, a.Manifest.Budget.Level()*reported/100)
			level := f.build().Manifest.Budget.Level()
			for gap := range 90 {
				f.cfg.ContextTokens = 12288 + level + gap
				b := f.build()
				if f.folds.calls() != 0 || b.Manifest.Budget.Level() > b.Manifest.Budget.InputLimit {
					t.Fatalf("%s, report %d%%, %d spare: %d fold calls, %+v", name, reported, gap, f.folds.calls(), b.Manifest.Budget)
				}
			}
		}
	}
}

// Many short messages add up to more, rounded one by one, than their request
// costs. A retry that only drops an image is still taken when it is smaller.
func TestResidentRetryIsJudgedByItsExactPrice(t *testing.T) {
	f := newEstimateFixture(t)
	f.cfg.ImageTokens, f.settings.TailTokens = 128, 18000
	var rows []store.Message
	for range 300 {
		rows = append(rows, store.Message{Role: "assistant", Text: "ok"}, store.Message{Role: "user", Text: "hey", Source: store.Source{Kind: "owner"}})
	}
	f.add(rows...)
	for n := range 2 {
		f.add(shot(t, n, screens(t, n, 10000))...)
	}
	a := f.build()
	level := a.Manifest.Budget.Level()
	b, err := f.m.BuildOverflowStep(context.Background(), f.id, "base", f.settings, level)
	if err != nil || b.Manifest.Budget.Level() >= level || len(b.media.Live) != 1 || f.folds.calls() != 0 {
		t.Fatalf("%v: %d after %d, live %v, %d fold calls", err, b.Manifest.Budget.Level(), level, b.media.Live, f.folds.calls())
	}
	if _, err = f.m.BuildOverflowStep(context.Background(), f.id, "base", f.settings, b.Manifest.Budget.Level()); !errors.Is(err, ErrBudget) {
		t.Fatalf("nothing is left to drop: %v", err)
	}
}
