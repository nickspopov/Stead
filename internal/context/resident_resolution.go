package context

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/context/resolution"
	"github.com/nickspopov/stead/internal/store"
)

// Bump only to reconsider existing Resident cuts under a changed selection
// policy. This is neither a release number nor a storage format version.
// Zero predates policy receipts. Downgrades must not overwrite newer cuts.
// Keep the receipt on Assembly.Accept: a discarded draft is not a transition.
const residentLayoutPolicy = 1

func (last Manifest) reconsider(policy int) (bool, error) {
	if last.LayoutPolicy < 0 || last.LayoutPolicy > policy {
		return false, fmt.Errorf("unsupported Resident layout policy %d (this build supports through %d); use a compatible build or restore a pre-upgrade backup", last.LayoutPolicy, policy)
	}
	if last.LayoutPolicy > 0 && last.Resolution == nil {
		return false, errors.New("missing accepted Resident resolution")
	}
	return last.LayoutPolicy < policy && len(last.Folds) > 0, nil
}

// ResolutionState is a receipt, not a second archive. Changes is a run-length
// encoding of the last accepted change sequence for each source interval.
type ResolutionState struct {
	Model        string             `json:"model,omitempty"`
	PromptTokens int                `json:"promptTokens,omitempty"`
	Tokens       int                `json:"tokens"`
	Sequence     int64              `json:"sequence"`
	Changes      []resolutionChange `json:"changes"`
	Prefix       string             `json:"prefix"`
	Head         int64              `json:"head,omitempty"`
	Path         resolution.Path    `json:"path"`
}
type resolutionChange struct {
	Through  int64 `json:"through"`
	Sequence int64 `json:"sequence"`
}

type residentChoice struct {
	system                          *systemMeasure
	prompt, extra, priorSystemBytes int
	index                           *residentIndex
	records                         map[int64]resolution.Summary
	times                           map[int64]int64
	input                           resolution.Input
	prefix                          string
	head, tail, request             int
	view                            *mediaView
	// limit is the model's input limit less the media that must be sent.
	limit int
	// sent are the rows whose media the last accepted request carried, charged
	// their estimate and explained the part of it that the report supports.
	sent               map[int]bool
	charged, explained int
	// safe and safeFixed are the safe prices (priceSafely), hidden what a row
	// costs more when its media are left out.
	safe, hidden []int
	safeFixed    int
}

// Both windows count text only: media have their own.
func (x *residentIndex) windows(settings store.ResidentSettings, last Manifest) (head, tail, request int) {
	// The head never takes a larger allowance than the configured recent window.
	limit := min(4000, settings.TailTokens)
	used := 0
	request = -1
	for i, r := range x.rows {
		if r.request {
			request = i
		}
		used += r.window
		if textTokens(used) <= limit && i+1 < len(x.rows) && x.rows[i+1].groupStart {
			head = i + 1
		}
	}
	head = x.opening(head, last)
	tail = len(x.rows)
	used = 0
	for i := len(x.rows) - 1; i >= 0; i-- {
		r := x.rows[i]
		used += r.window
		if !r.groupStart {
			continue
		}
		if tail < len(x.rows) && textTokens(used) > settings.TailTokens {
			break
		}
		tail = i
	}
	if request >= 0 && x.rows[request].opaque {
		tail = min(tail, request)
	}
	// Media that no response followed are never folded away unseen.
	unseen := false
	for i := len(x.rows) - 1; i >= 0 && (x.rows[i].input || x.rows[i].tool || unseen); i-- {
		unseen = unseen || x.rows[i].hasMedia()
		if unseen && x.rows[i].groupStart {
			tail = min(tail, max(i, head))
			unseen = false
		}
	}
	return
}

// opening is the end of the protected opening: head, or an earlier boundary that
// stored folds already use. An earlier release drew the line by the image prices
// of its model, and a fold that starts inside the opening cannot be selected. So
// with media in the opening the line is read from the folds, never worked out
// again; without, it was always the same.
func (x *residentIndex) opening(head int, last Manifest) int {
	if !slices.ContainsFunc(x.rows[:head], sourceMetric.hasMedia) {
		return head
	}
	bound, whole := head, false
	for _, f := range x.folds {
		first, end := x.position(f.First), x.position(f.Last)+1
		switch {
		case first > 0:
			bound = min(bound, first)
		case end > head:
			whole = true
		case f.Level == 1:
			bound = min(bound, end)
		}
	}
	// A layout without an opening folds from the first message on.
	if whole && last.LayoutPolicy == residentLayoutPolicy && last.Resolution != nil && last.Resolution.Head == 0 {
		return 0
	}
	return bound
}

func (c *residentChoice) headID() int64 {
	if c.head == 0 {
		return 0
	}
	return c.index.rows[c.head-1].id
}

func (c *residentChoice) add(f store.SummaryRecord) error {
	x := c.index
	rows := x.rows
	first, last := x.position(f.FromID), x.position(f.ThroughID)
	if first >= len(rows) || last >= len(rows) || first > last || rows[first].id != f.FromID || rows[last].id != f.ThroughID || !rows[first].groupStart || (last+1 < len(rows) && !rows[last+1].groupStart) || (last+1 == len(rows) && len(x.pending) > 0) || f.ConversationID != x.conversation || f.Level < 1 || strings.TrimSpace(f.Text) == "" {
		return fmt.Errorf("invalid Resident fold %d: not a closed source range", f.ID)
	}
	pair := foldPair(f, map[int64]int64{f.FromID: rows[first].at, f.ThroughID: rows[last].at})
	cost := (len(pair[0].Text) + len(pair[1].Text) + 34) / 3
	c.include(resolution.Summary{ID: f.ID, Level: f.Level, First: f.FromID, Last: f.ThroughID, RecallTokens: cost})
	return nil
}
func (c *residentChoice) include(s resolution.Summary) {
	c.records[s.ID] = s
	x := c.index
	first, last := x.position(s.First), x.position(s.Last)
	if first < c.head || last >= c.tail || first <= c.request && c.request <= last {
		return
	}
	c.times[s.First] = x.rows[first].at
	c.times[s.Last] = x.rows[last].at
	c.input.Summaries = append(c.input.Summaries, s)
}

// Rebuild the previous cut from one ordered stream of source IDs and one of
// fold IDs. Neither global ID adjacency nor a single fold boundary is assumed.
func (c *residentChoice) previous(last Manifest, policy int) error {
	cold, err := last.reconsider(policy)
	if err != nil {
		return err
	}
	receipt := last.Resolution
	if receipt == nil {
		// An old prefix-only layout cannot express mixed cuts. Reconsider it
		// once, but carry a previously all-raw history without disturbing it.
		if len(last.Folds) > 0 || len(last.HistoryIDs) == 0 {
			return nil
		}
		receipt = &ResolutionState{Sequence: 1, Changes: []resolutionChange{{last.HistoryIDs[len(last.HistoryIDs)-1], 1}}}
	}
	prior := &resolution.Presentation{CurrentSeq: receipt.Sequence + 1, Leaves: make(map[int64]resolution.Presented)}
	cache := &resolution.CacheRef{}
	rows := c.index.rows
	raw, folds, changes := last.HistoryIDs, last.Folds, receipt.Changes
	invalid := errors.New("invalid accepted Resident layout")
	var through int64
	for i := 0; len(raw)+len(folds) > 0; {
		if i >= len(rows) {
			return invalid
		}
		r := rows[i]
		end := i
		var p resolution.Presented
		if len(raw) > 0 && raw[0] == r.id {
			raw = raw[1:]
			cache.Units = append(cache.Units, resolution.Unit{ID: r.id})
		} else {
			if len(folds) == 0 {
				return invalid
			}
			f, ok := c.records[folds[0]]
			if !ok || f.First != r.id {
				return invalid
			}
			folds = folds[1:]
			through = f.Last
			end = c.index.position(through)
			p.Level = f.Level
			p.Summary = f.ID
			cache.Units = append(cache.Units, resolution.Unit{ID: f.ID, Summary: true})
		}
		for ; i <= end; i++ {
			if len(changes) == 0 || changes[0].Through < rows[i].id || changes[0].Sequence > receipt.Sequence || changes[0].Sequence < 1 {
				return invalid
			}
			p.LastChanged = changes[0].Sequence
			prior.Leaves[rows[i].id] = p
			if changes[0].Through == rows[i].id {
				changes = changes[1:]
			}
		}
	}
	if through != last.SummaryThrough || len(changes) > 0 {
		return invalid
	}
	if cold {
		return nil
	}
	c.input.Prior = prior
	if receipt.Prefix == c.prefix && len(cache.Units) > 0 {
		cache.Markers = []int{len(cache.Units)}
		c.input.Cache = cache
	}
	return nil
}

// fitTail bounds the recent window of settings made for a larger model window
// than cfg's. All of it is protected from folding, so one that fills the model
// window leaves nothing to fold. It is used only when no layout fits with the
// settings as they are, and then for the preparation after that run.
// limit is what the window leaves for text.
func fitTail(settings store.ResidentSettings, limit int) store.ResidentSettings {
	if limit < settings.BudgetTokens {
		settings.TailTokens = min(settings.TailTokens, limit/2)
	}
	return settings
}

func (m *Manager) choice(ctx context.Context, id, system string, cfg Config, settings store.ResidentSettings, p projection) (*residentChoice, error) {
	x, err := m.sourceIndex(ctx, id, cfg)
	if err != nil {
		return nil, err
	}
	view, sent, err := m.mediaView(ctx, id, x, p.Manifest)
	if err != nil {
		return nil, err
	}
	c := &residentChoice{view: view, sent: sent, index: x, records: map[int64]resolution.Summary{}, times: map[int64]int64{}, prefix: residentPrefix(cfg, system), system: measureSystem(cfg, system)}
	c.head, c.tail, c.request = x.windows(settings, p.Manifest)
	in := &c.input
	in.Policy = resolution.DefaultPolicy()
	in.Search = resolution.DefaultSearch()
	if strings.HasPrefix(cfg.Model, "openai-codex/") {
		in.Policy.CacheWritePrice = 1
	}
	// Do not split the newest owned interval when the unowned suffix
	// alone still fills at least half the requested recent window.
	var through int64
	for _, s := range x.folds {
		through = max(through, s.Last)
	}
	if end := x.position(through + 1); end > c.tail && end < len(x.rows) {
		size := 0
		for _, r := range x.rows[end:] {
			size += r.window
		}
		if 2*textTokens(size) >= settings.TailTokens && (c.request < 0 || !x.rows[c.request].opaque || c.request >= end) {
			c.tail = end
		}
	}
	view.recent(c.tail)
	// Folding text cannot make room for the bytes of media that must be sent.
	if n := view.load(view.any).bytes; n > MaxImageBytes {
		return nil, fmt.Errorf("%d bytes, limit %d; nothing was folded, and a new message continues without the older ones: %w", n, MaxImageBytes, ErrMedia)
	}
	c.limit = x.limit - view.load(view.required).tokens
	if c.limit <= textTokens(len(system)+2) {
		return nil, fmt.Errorf("the system text and the images that must be sent leave no room for history in %d tokens: %w", x.limit, ErrBudget)
	}
	in.Budget = resolution.Budget{MaxTokens: min(settings.BudgetTokens, c.limit), FixedTokens: textTokens(len(system) + 2)}
	for _, s := range x.folds {
		c.include(s)
	}
	if err = c.previous(p.Manifest, residentLayoutPolicy); err != nil {
		return nil, err
	}
	// Labels are priced only against the model's limit (safe): text is selected
	// for the budget as if there had never been media, so they fold nothing.
	in.Leaves = make([]resolution.Leaf, len(x.rows))
	c.safe, c.hidden, c.safeFixed = make([]int, len(x.rows)), make([]int, len(x.rows)), in.Budget.FixedTokens
	for i, r := range x.rows {
		c.safe[i] = textTokens(r.bytes + 2)
		c.hidden[i] = textTokens(r.bytes+r.label+2) - c.safe[i]
		in.Leaves[i] = resolution.Leaf{ID: r.id, Tokens: c.safe[i], Salience: r.salience, Protected: i < c.head || i >= c.tail || i == c.request}
	}
	if p.Measure != nil && p.Measure.Mode != c.system.Mode {
		in.Cache = nil
	} else {
		c.calibrate(p, cfg, system)
	}
	return c, nil
}

func (c *residentChoice) receipt(result resolution.Result) *ResolutionState {
	state := &ResolutionState{Tokens: result.Diagnostics.Selected.Tokens, Sequence: 1, Prefix: c.prefix, Head: c.headID(), Path: result.Diagnostics.Path}
	prior := c.input.Prior
	if prior != nil {
		state.Sequence = prior.CurrentSeq
	}
	for i, r := range c.index.rows {
		seq := state.Sequence
		if prior != nil {
			if p, ok := prior.Leaves[r.id]; ok && p.Level == result.Levels[i] {
				seq = p.LastChanged
			}
		}
		n := len(state.Changes)
		if n > 0 && state.Changes[n-1].Sequence == seq {
			state.Changes[n-1].Through = r.id
		} else {
			state.Changes = append(state.Changes, resolutionChange{r.id, seq})
		}
	}
	return state
}

// optionalMedia says how much of the optional media a draft may send: what the
// soft budget leaves, whatever the model's limit allows, or none.
type optionalMedia int

const (
	optionalSoft optionalMedia = iota
	optionalAny
	optionalNone
)

// render reads only the selected raw runs, never replaying provider data from
// a folded exchange. Event times still refer to the full source timeline.
func (m *Manager) render(ctx context.Context, id, system string, c *residentChoice, result resolution.Result, cfg Config, settings store.ResidentSettings, last Manifest, optional optionalMedia) (Assembly, error) {
	x := c.index
	rows := x.rows
	limit := x.limit
	soft := min(settings.BudgetTokens, limit)
	// A draft that is priced out leaves the choice as it was.
	view := *c.view
	room := soft - result.Diagnostics.Selected.Tokens - view.load(view.required).tokens
	switch optional {
	case optionalNone:
		view.hide(view.end(), view.optional)
	case optionalAny:
		room = limit
	}
	view.fit(func(i int) bool { return result.Levels[i] == 0 }, max(room, soft/optionalShare), limit, func(v *mediaView) int {
		return c.safeText(result, v) + c.safeMedia(v, v.any)
	})
	live := map[int]bool{}
	for _, i := range view.live {
		live[i] = true
	}
	manifest := Manifest{LayoutPolicy: residentLayoutPolicy, PromptVersion: cfg.PromptVersion, Resolution: c.receipt(result), BuiltNS: time.Now().UnixNano()}
	var shown []store.Message
	cursor := 0
	for i := 0; i < len(result.Units); {
		unit := result.Units[i]
		if unit.Summary {
			f, err := m.state.Summary(ctx, unit.ID)
			if err != nil {
				return Assembly{}, err
			}
			if f.ConversationID != id || f.ThroughID != c.records[unit.ID].Last {
				return Assembly{}, errors.New("selected fold does not match the source archive")
			}
			if cursor >= len(rows) || f.FromID != rows[cursor].id {
				return Assembly{}, errors.New("fold does not continue the selected history")
			}
			shown = append(shown, foldPair(f, c.times)...)
			manifest.Folds = append(manifest.Folds, f.ID)
			manifest.SummaryThrough = f.ThroughID
			cursor = x.position(f.ThroughID) + 1
			before := x.clock
			if cursor < len(rows) {
				before = rows[cursor].before
			}
			manifest.OwnerNS = before.owner
			manifest.TurnNS = before.turn
			i++
			continue
		}
		start := cursor
		for i < len(result.Units) && !result.Units[i].Summary {
			if cursor >= len(rows) || result.Units[i].ID != rows[cursor].id {
				return Assembly{}, errors.New("raw message does not continue the selected history")
			}
			manifest.HistoryIDs = append(manifest.HistoryIDs, rows[cursor].id)
			i++
			cursor++
		}
		var without []int64
		for j := start; j < cursor; j++ {
			if rows[j].hasMedia() && !live[j] {
				without = append(without, rows[j].id)
			}
		}
		raw, err := m.state.TimedRangeWithout(ctx, id, rows[start].id, rows[cursor-1].id, without)
		if err != nil {
			return Assembly{}, err
		}
		if len(raw) != cursor-start {
			return Assembly{}, errors.New("selected raw history missing")
		}
		for j := range raw {
			if r := rows[start+j]; r.hasMedia() && !live[start+j] {
				raw[j].Text += mediaLabel(r)
			}
		}
		shown = append(shown, withEventTimes(raw, rows[start].before)...)
	}
	if cursor != len(rows) {
		return Assembly{}, errors.New("incomplete Resident history selection")
	}
	size, media, err := residentWeight(shown, cfg)
	if err != nil {
		return Assembly{}, err
	}
	decoded, err := historyMediaBytes(shown)
	if err != nil {
		return Assembly{}, err
	}
	threshold := soft
	b := Budget{ContextTokens: cfg.ContextTokens, ReservedOutputTokens: cfg.ReservedOutputTokens, SafetyTokens: cfg.SafetyTokens, InputLimit: limit, CompactAt: threshold, WarnAt: threshold, EstimateBasis: "bytes", ByteInputTokens: len(system) + size, MediaTokens: media, ImageTokens: cfg.ImageTokens, ImageBytes: decoded, ImageBytesLimit: MaxImageBytes}
	b.EstimatedInputTokens = b.ByteInputTokens
	if c.prompt > 0 && slices.Equal(last.Folds, manifest.Folds) && len(last.HistoryIDs) <= len(manifest.HistoryIDs) && slices.Equal(last.HistoryIDs, manifest.HistoryIDs[:len(last.HistoryIDs)]) {
		// Price an append exactly: what the report covered, then the growth. A
		// label that vanished must not hide what was added.
		history := last.Budget.ByteInputTokens - last.Budget.MediaTokens - c.priorSystemBytes
		vanished := 0
		for _, i := range view.live {
			if !c.sent[i] && rows[i].id <= last.HistoryIDs[len(last.HistoryIDs)-1] {
				vanished += rows[i].label
			}
		}
		added := size - media - history + vanished
		b.EstimatedInputTokens = c.prompt - c.explained + c.extra + textTokens(max(0, added)+2) + c.safeMedia(&view, view.any)
		b.EstimateBasis = "usage"
	} else if c.prompt > 0 {
		b.EstimatedInputTokens = c.safeText(result, &view) + c.safeMedia(&view, view.any)
		b.EstimateBasis = "calibrated"
	}
	if b.Level() > limit || decoded > MaxImageBytes {
		return Assembly{}, fmt.Errorf("selected history requires %d of %d tokens and %d of %d media bytes: %w", b.Level(), limit, decoded, MaxImageBytes, ErrBudget)
	}
	manifest.Budget = b
	return Assembly{media: view.state(), measure: c.system, System: system, History: shown, Manifest: manifest}, nil
}

func (m *Manager) resolveResident(ctx context.Context, id, system string, cfg Config, settings store.ResidentSettings, p projection, w *writer, rejected int) (Assembly, error) {
	if p.SummaryID != 0 || p.Legacy != nil {
		return Assembly{}, errors.New("resident projection has a compaction summary")
	}
	last := p.Manifest
	if _, err := last.reconsider(residentLayoutPolicy); err != nil {
		return Assembly{}, err
	}
	if last.Resolution == nil {
		if _, err := m.acceptedFolds(ctx, id, last); err != nil {
			return Assembly{}, err
		}
	}
	c, err := m.choice(ctx, id, system, cfg, settings, p)
	if err != nil {
		return Assembly{}, err
	}
	if w.spread && !c.spreadSurplus(last) {
		return Assembly{}, ErrBudget
	}
	in := &c.input
	// The retry of a rejected request sends no optional media and must cost
	// less than it by the safe price.
	tight, before := rejected != 0, rejected
	if tight {
		c.view.hide(c.view.end(), c.view.optional)
		rejected -= c.safeMedia(c.view, c.view.required)
		if !c.selectSafely(min(in.Budget.MaxTokens, rejected-1)) {
			return Assembly{}, ErrBudget
		}
	}
	render := func(result resolution.Result) (Assembly, error) {
		draft := func(optional optionalMedia) (Assembly, error) {
			return m.render(ctx, id, system, c, result, cfg, settings, last, optional)
		}
		if before != 0 {
			a, err := draft(optionalNone)
			if err == nil && a.Manifest.Budget.Level() >= before {
				return Assembly{}, fmt.Errorf("the retry is not smaller: %w", ErrBudget)
			}
			return a, err
		}
		a, err := draft(optionalSoft)
		// A label can cost more than the media it stands for.
		if errors.Is(err, ErrBudget) && c.view.load(c.view.optional).bytes > 0 {
			return draft(optionalAny)
		}
		return a, err
	}
	// tighten selects once more by the safe price when a layout chosen by the
	// expected one is over the model's limit.
	tighten := func(err error) bool {
		if tight || !errors.Is(err, ErrBudget) {
			return false
		}
		tight = true
		return c.selectSafely(c.index.limit - c.safeMedia(c.view, c.view.required))
	}
	var production *layout
	allow := func() (bool, error) {
		if w.epoch == 0 {
			r, err := m.state.Resident(ctx, id)
			if err != nil {
				return false, err
			}
			w.epoch = r.Epoch
		}
		return true, nil
	}
	for {
		result, err := resolution.Solve(ctx, *in)
		if err != nil {
			return Assembly{}, err
		}
		if !result.Exhausted {
			a, err := render(result)
			if tighten(err) {
				continue
			}
			return a, err
		}
		// The solver adds rows up rounded, a draft has its exact price: call no
		// author, and refuse nothing, before a draft was tried.
		if tight {
			if a, err := render(result); !errors.Is(err, ErrBudget) {
				return a, err
			}
		}
		if production == nil {
			// Call no author for a layout that no fold can make fit.
			grace := in.Budget.MaxTokens + in.Budget.MaxTokens*35/100
			if rejected != 0 {
				grace = min(grace, rejected-1)
			}
			if c.hopeless(grace) {
				return Assembly{}, fmt.Errorf("the protected windows do not fit: %w", ErrBudget)
			}
			l, err := m.productionLayout(ctx, id, c.headID(), c.index, c.tail)
			if err != nil {
				return Assembly{}, err
			}
			production = &l
			w.head = c.headID()
			w.opening = w.head > 0 && len(c.records) == 0
		}
		w.emergency = tight || result.Diagnostics.Selected.Tokens > min(c.limit, in.Budget.MaxTokens+in.Budget.MaxTokens*35/100)
		changed, err := w.produce(ctx, production, true, allow)
		if err != nil {
			var failure *SummaryFailure
			if ctx.Err() != nil || rejected != 0 || !errors.As(err, &failure) && !errors.Is(err, ErrBudget) {
				return Assembly{}, err
			}
		}
		if changed {
			for _, f := range production.folds {
				if _, ok := c.records[f.ID]; !ok {
					if err = c.add(f); err != nil {
						return Assembly{}, err
					}
				}
			}
			continue
		}
		// The configurable target can be exceeded when no prepared cut fits;
		// neither the provider limit nor a rejected size gets this grace.
		score := result.Diagnostics.Selected
		if tight || score.Tokens > in.Budget.MaxTokens+in.Budget.MaxTokens*35/100 {
			return Assembly{}, errors.Join(err, fmt.Errorf("no smaller layout fits the protected windows: %w", ErrBudget))
		}
		a, renderErr := render(result)
		// A failed author call is not repeated for a tighter layout.
		if err == nil && tighten(renderErr) {
			continue
		}
		if renderErr != nil {
			return Assembly{}, errors.Join(err, renderErr)
		}
		return a, nil
	}
}

// InspectionBudget returns the accepted Resident input in token units. Keep
// the planning estimate and portable weight intact on the stored manifest.
func (m Manifest) InspectionBudget() Budget {
	b := m.Budget
	if r := m.Resolution; r != nil && r.PromptTokens > 0 {
		b.EstimatedInputTokens = r.PromptTokens
		b.EstimateBasis = "reported"
	} else {
		b.EstimatedInputTokens = b.Level()
	}
	return b
}

// RecordResidentUsage binds the provider count to this draft, never to the
// last attempt in the timing log. A discarded completion has no effect on
// the next estimate. The caller commits Accept with the answer or tool batch.
func (a *Assembly) RecordResidentUsage(id, model string, tokens int) error {
	if a.Manifest.Resolution == nil || tokens <= 0 {
		return nil
	}
	a.Manifest.Resolution.Model = model
	a.Manifest.Resolution.PromptTokens = tokens
	data, err := json.Marshal(projection{Manifest: a.Manifest, Measure: a.measure})
	if err != nil {
		return err
	}
	a.Accept["context:projection:"+id] = data
	return nil
}

func residentPrefix(cfg Config, system string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Model+"\x00"+cfg.Thinking+"\x00"+system)))
}
