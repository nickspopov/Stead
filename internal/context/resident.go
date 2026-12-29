package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// BuildStep assembles a Resident request by selecting raw messages and folds
// from immutable history. Under pressure it folds closed segments into
// immutable L1 records and merges folds into higher levels, reusing records
// already prepared. It writes nothing else: the proposed projection is in
// Assembly.Accept, for the caller to commit together with a valid step.
func (m *Manager) BuildStep(ctx context.Context, id, baseSystem string, settings store.ResidentSettings) (Assembly, error) {
	return m.BuildStepWithAuthor(ctx, id, baseSystem, baseSystem, settings)
}

// BuildStepWithAuthor is BuildStep with a separate owner-free base for fold and merge authors.
func (m *Manager) BuildStepWithAuthor(ctx context.Context, id, baseSystem, authorBase string, settings store.ResidentSettings) (Assembly, error) {
	unlock := m.lock(id)
	defer unlock()
	return m.buildStep(ctx, id, baseSystem, authorBase, settings, 0)
}

// BuildOverflowStep is BuildStep after the provider rejected a request as too
// long. rejected is that request's estimate (Budget.Level). The retry must cost
// less in the same units, even if the rejected layout was never accepted.
func (m *Manager) BuildOverflowStep(ctx context.Context, id, baseSystem string, settings store.ResidentSettings, rejected int) (Assembly, error) {
	return m.BuildOverflowStepWithAuthor(ctx, id, baseSystem, baseSystem, settings, rejected)
}

// BuildOverflowStepWithAuthor is BuildOverflowStep with a separate owner-free base for fold and merge authors.
func (m *Manager) BuildOverflowStepWithAuthor(ctx context.Context, id, baseSystem, authorBase string, settings store.ResidentSettings, rejected int) (Assembly, error) {
	unlock := m.lock(id)
	defer unlock()
	if rejected <= 0 {
		return Assembly{}, ErrBudget
	}
	return m.buildStep(ctx, id, baseSystem, authorBase, settings, rejected)
}

// carry holds the times of the newest owner message and assistant turn at
// or before the fold boundary, so event times after it need no older rows.
type carry struct{ owner, turn int64 }

func (c *carry) see(msg store.Message) {
	switch {
	case msg.CreatedNS == 0:
	case msg.Role == "user" && requester(msg.Source) == "the owner":
		c.owner = msg.CreatedNS
	case msg.Role == "assistant":
		c.turn = msg.CreatedNS
	}
}

// textTokens estimates the tokens of UTF-8 text as the thresholds count
// them: a token per three bytes.
func textTokens(bytes int) int { return bytes / 3 }

// layout is the production frontier: folds of any level, oldest first,
// ending at through, then the closed, producible source rows.
type layout struct {
	request         int64 // protected request group in the production interval, if any
	openingChildren []store.SummaryRecord
	folds           []store.SummaryRecord
	active          []store.Message
	through         int64
}

// action is the planner's next change to a layout: level 1 folds
// active[:end]; level n > 1 merges folds[first:first+count], all of level
// n-1, into one record. Level 0 is none.
type action struct {
	level, end, first, count int
}

// merge returns the merge of the oldest k records of the oldest run of at
// least least records of one level, choosing the lowest such level.
func merge(folds []store.SummaryRecord, least, k int) action {
	var best action
	for i := 0; i < len(folds); {
		j := i + 1
		for j < len(folds) && folds[j].Level == folds[i].Level {
			j++
		}
		if j-i >= least && (best.level == 0 || folds[i].Level+1 < best.level) {
			best = action{level: folds[i].Level + 1, first: i, count: min(k, j-i)}
		}
		i = j
	}
	return best
}

// covers returns how much of a's input record r replaces: the active
// messages (level 1) or folds (level n > 1) it covers from a's start. Zero
// means r reaches beyond a's input and is not usable yet; a record ending
// elsewhere is an error.
func covers(l layout, a action, r store.SummaryRecord) (int, error) {
	if a.level == 1 {
		candidate := l.active[:a.end]
		if r.ThroughID > candidate[len(candidate)-1].ID {
			return 0, nil
		}
		parts, err := groups(candidate)
		if err != nil {
			return 0, err
		}
		for _, g := range parts {
			if g.complete && candidate[g.end-1].ID == r.ThroughID {
				return g.end, nil
			}
		}
		return 0, fmt.Errorf("prepared fold %d ends at [m%d], not at a closed exchange", r.ID, r.ThroughID)
	}
	// A record prepared under a wider fan-in may cover more of the run.
	end := a.first
	for end < len(l.folds) && l.folds[end].Level == l.folds[a.first].Level {
		end++
	}
	run := l.folds[a.first:end]
	if r.ThroughID > run[len(run)-1].ThroughID {
		return 0, nil
	}
	for n := 2; n <= len(run); n++ {
		if run[n-1].ThroughID == r.ThroughID {
			return n, nil
		}
	}
	return 0, fmt.Errorf("prepared L%d fold %d ends at [m%d], not at the end of a merged record", r.Level, r.ID, r.ThroughID)
}

// apply replaces what record r covers, n items of a's input, with r.
func (l *layout) apply(a action, r store.SummaryRecord, n int) {
	if a.level > 1 {
		l.folds = append(append(l.folds[:a.first:a.first], r), l.folds[a.first+n:]...)
		return
	}
	l.folds = append(l.folds[:len(l.folds):len(l.folds)], r)
	l.active = l.active[n:]
	l.through = r.ThroughID
}

// start is the first message a's record covers.
func (l layout) start(a action) int64 {
	if a.level == 1 {
		return l.active[0].ID
	}
	return l.folds[a.first].FromID
}

// writer makes the records of one Resident operation: the conversation's
// model folds or merges and AddFold keeps the first record at a start.
type writer struct {
	base      string
	head      int64
	opening   bool
	emergency bool
	spread    bool // price with residentChoice.spreadSurplus
	m         *Manager
	id        string
	cfg       Config
	summarize SummarizeFunc
	settings  store.ResidentSettings
	epoch     int64
	prior     []store.SummaryRecord
	// calls counts summarizer calls.
	calls int
}

// prepared returns the record stored for a's start and what it covers, or
// found false when there is none.
func (w *writer) prepared(ctx context.Context, l layout, a action) (record store.SummaryRecord, n int, found bool, err error) {
	record, err = w.m.state.FoldAt(ctx, w.id, a.level, l.start(a))
	if errors.Is(err, store.ErrNotFound) {
		return store.SummaryRecord{}, 0, false, nil
	}
	if err != nil {
		return store.SummaryRecord{}, 0, false, err
	}
	n, err = covers(l, a, record)
	return record, n, true, err
}

// write calls the summarizer for a and stores the record. The record kept
// may be another writer's for the same start; n is zero when it is not
// usable yet.
func (w *writer) write(ctx context.Context, l layout, a action) (record store.SummaryRecord, n int, err error) {
	if w.summarize == nil {
		return store.SummaryRecord{}, 0, fmt.Errorf("folding requires a summarizer: %w", ErrBudget)
	}
	w.prior = append(l.openingChildren[:len(l.openingChildren):len(l.openingChildren)], l.folds...)
	call := &foldCall{limit: w.outputLimit(), model: w.cfg.Model}
	var rows []store.Message
	var children []store.SummaryRecord
	if a.level == 1 {
		rows = l.active[:a.end]
	} else {
		children = l.folds[a.first : a.first+a.count]
	}
	var prompt string
	var clipTools bool
	var through int64
	for {
		prompt, err = w.authorRequest(ctx, call, rows, children, clipTools)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrBudget) {
			return store.SummaryRecord{}, 0, err
		}
		if a.level > 1 && len(children) > 2 {
			children = children[:len(children)-1]
			continue
		}
		if a.level == 1 && rows[0].ID > w.head {
			parts, e := groups(rows)
			if e != nil {
				return store.SummaryRecord{}, 0, e
			}
			if len(parts) > 1 {
				rows = rows[:parts[(len(parts)-1)/2].end]
				continue
			}
			// One oversized tool exchange cannot be split. Preserve its IDs and
			// both ends of large tool fields, explicitly marking elided bytes.
			if !clipTools && len(parts) == 1 && len(rows) > 1 {
				clipTools = true
				continue
			}
		}
		return store.SummaryRecord{}, 0, err
	}
	if a.level == 1 {
		through = rows[len(rows)-1].ID
	} else {
		through = children[len(children)-1].ThroughID
	}
	w.calls++
	text, err := w.summarize(context.WithValue(ctx, foldOutputKey{}, call), prompt)
	if err != nil {
		return store.SummaryRecord{}, 0, fmt.Errorf("fold: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return store.SummaryRecord{}, 0, err
	}
	from := l.start(a)
	if strings.TrimSpace(text) == "" {
		return store.SummaryRecord{}, 0, &CompactionError{Kind: "empty", Attempts: 1, Through: through}
	}
	if w.settings.FoldTargetTokens == 0 && len(text) > w.settings.FoldTokens {
		return store.SummaryRecord{}, 0, fmt.Errorf("L%d fold of [m%d] to [m%d] has %d UTF-8 bytes, over the %d allowed: %w", a.level, from, through, len(text), w.settings.FoldTokens, errFoldSize)
	}
	record, err = w.m.state.AddFold(ctx, store.SummaryRecord{ConversationID: w.id, FromID: from, ThroughID: through, Text: text, Model: call.model, CreatedNS: time.Now().UnixNano(), Level: a.level}, w.epoch)
	if err != nil {
		return store.SummaryRecord{}, 0, err
	}
	n, err = covers(l, a, record)
	return record, n, err
}

// next applies to l the first of acts that a record covers now: one already
// stored, or one written when call allows a summarizer call. An action
// without a usable record passes to the next. It reports whether l changed.
func (w *writer) next(ctx context.Context, l *layout, acts []action, call func() (bool, error)) (bool, error) {
	var skipped error
	for _, a := range acts {
		record, n, found, err := w.prepared(ctx, *l, a)
		if err != nil {
			return false, err
		}
		if !found {
			allowed, err := call()
			if err != nil {
				return false, err
			}
			if !allowed {
				continue
			}
			before := w.calls
			if record, n, err = w.write(ctx, *l, a); err != nil {
				if a.level > 1 && w.calls == before && errors.Is(err, ErrBudget) {
					skipped = err
					continue
				}
				return false, err
			}
		}
		if n > 0 {
			l.apply(a, record, n)
			return true, nil
		}
	}
	return false, skipped
}

func attribution(model string) string {
	if model == "" {
		return "an unrecorded model"
	}
	return model
}

// span renders a message reference with its source time when known.
func span(times map[int64]int64, id int64) string {
	if at := times[id]; at != 0 {
		return fmt.Sprintf("[m%d] (%s)", id, Clock(at))
	}
	return fmt.Sprintf("[m%d]", id)
}

// Prepare writes, in the background, the records the planner will need,
// starting from prepared roots: whole closed segments and the merges
// that follow them. It reuses records already prepared, makes at most
// maxCalls summarizer calls, and stops at a partial segment, a record not
// usable yet, or a Resident that is no longer On at epoch. It never changes
// the visible layout and holds no lock across calls: a foreground build may
// write the same start, and the first record at a start is kept.
func (m *Manager) Prepare(ctx context.Context, id string, settings store.ResidentSettings, epoch int64, maxCalls int) (int, error) {
	return m.PrepareWithSystem(ctx, id, settings, epoch, maxCalls, settings.Prompt)
}
func (m *Manager) PrepareWithSystem(ctx context.Context, id string, settings store.ResidentSettings, epoch int64, maxCalls int, base string) (int, error) {
	if err := settings.Validate(); err != nil {
		return 0, err
	}
	cfg, summarize, err := m.request(ctx, id)
	if err != nil {
		return 0, err
	}
	if cfg.NoCompaction {
		return 0, errors.New("the Resident needs a context that Stead folds; this model's provider keeps its own")
	}
	unlock := m.lock(id)
	p, err := m.loadProjection(ctx, id)
	if err == nil {
		_, err = p.Manifest.reconsider(residentLayoutPolicy)
	}
	if err != nil {
		unlock()
		return 0, err
	}
	x, err := m.sourceIndex(ctx, id, cfg)
	if err == nil && p.Manifest.BoundedTail {
		var v *mediaView
		if v, _, err = m.mediaView(ctx, id, x, p.Manifest); err == nil {
			_, tail, _ := x.windows(settings, p.Manifest)
			v.recent(tail)
			settings = fitTail(settings, x.limit-v.load(v.required).tokens)
		}
	}
	var head int64
	var tail int
	if err == nil {
		var n int
		n, tail, _ = x.windows(settings, p.Manifest)
		if n > 0 {
			head = x.rows[n-1].id
		}
	}
	var l layout
	opening := err == nil && head > 0 && len(x.folds) == 0
	if err == nil {
		l, err = m.productionLayout(ctx, id, head, x, tail)
	}
	unlock()
	if err != nil {
		return 0, err
	}
	w := writer{m: m, id: id, cfg: cfg, summarize: summarize, settings: settings, epoch: epoch, head: head, base: base, opening: opening}
	call := func() (bool, error) {
		if w.calls == maxCalls {
			return false, nil
		}
		resident, err := m.state.Resident(ctx, id)
		if err != nil {
			return false, err
		}
		if resident.Mode != store.ResidentOn || resident.Epoch != epoch {
			return false, fmt.Errorf("the Resident is not On at epoch %d: %w", epoch, store.ErrInvalidState)
		}
		return true, nil
	}
	for {
		changed, err := w.produce(ctx, &l, false, call)
		if err != nil || !changed {
			return w.calls, err
		}
	}
}

func (m *Manager) buildStep(ctx context.Context, id, baseSystem, authorBase string, settings store.ResidentSettings, rejected int) (Assembly, error) {
	if err := settings.Validate(); err != nil {
		return Assembly{}, err
	}
	cfg, summarize, err := m.request(ctx, id)
	if err != nil {
		return Assembly{}, err
	}
	if cfg.NoCompaction {
		return Assembly{}, errors.New("the Resident needs a context that Stead folds; this model's provider keeps its own")
	}
	head, err := m.memory.Revision(ctx)
	if err != nil {
		return Assembly{}, fmt.Errorf("committed memory: %w", err)
	}
	snapshot, notes, err := m.pinnedMemory(ctx, id)
	if err != nil {
		return Assembly{}, fmt.Errorf("committed memory: %w", err)
	}
	if snapshot.Revision == "" || strings.TrimSpace(snapshot.Text) == "" {
		return Assembly{}, errors.New("empty committed memory snapshot")
	}
	p, err := m.loadProjection(ctx, id)
	if err != nil {
		return Assembly{}, err
	}
	system := residentHeader(baseSystem, snapshot, notes)
	spread := false
	resolve := func(settings store.ResidentSettings) (Assembly, error) {
		w := writer{spread: spread, m: m, id: id, cfg: cfg, summarize: summarize, settings: settings, base: authorBase}
		return m.resolveResident(ctx, id, system, cfg, settings, p, &w, rejected)
	}
	a, err := m.fitting(ctx, id, cfg, settings, p, resolve)
	if refit(ctx, err) {
		spread = true
		if again, retryErr := m.fitting(ctx, id, cfg, settings, p, resolve); retryErr == nil || !errors.Is(retryErr, ErrBudget) {
			a, err = again, retryErr
		}
	}
	if err != nil {
		return Assembly{}, err
	}
	a.Manifest.MemorySHA, a.Manifest.MemoryBase = head, snapshot.Revision
	a.Notes = notes
	data, err := json.Marshal(projection{Manifest: a.Manifest, Measure: a.measure})
	if err != nil {
		return Assembly{}, err
	}
	media, err := json.Marshal(a.media)
	if err != nil {
		return Assembly{}, err
	}
	a.Accept = map[string]json.RawMessage{"context:projection:" + id: data, mediaKey(id): media}
	return a, nil
}

// errFoldSize reports a fold that its author wrote over the allowed size.
var errFoldSize = fmt.Errorf("the fold is too long: %w", ErrBudget)

// refit reports whether other settings or prices may still make a layout fit
// after err. A summarizer call that failed or wrote too much is not repeated
// with them: the next run tries again.
func refit(ctx context.Context, err error) bool {
	var failure *SummaryFailure
	return errors.Is(err, ErrBudget) && !errors.Is(err, ErrMedia) && !errors.Is(err, errFoldSize) && !errors.As(err, &failure) && ctx.Err() == nil
}

// fitting resolves with settings, and when no layout fits with a bounded tail.
func (m *Manager) fitting(ctx context.Context, id string, cfg Config, settings store.ResidentSettings, p projection, resolve func(store.ResidentSettings) (Assembly, error)) (Assembly, error) {
	a, err := resolve(settings)
	if refit(ctx, err) {
		x, indexErr := m.sourceIndex(ctx, id, cfg)
		if indexErr != nil {
			return Assembly{}, indexErr
		}
		v, _, viewErr := m.mediaView(ctx, id, x, p.Manifest)
		if viewErr != nil {
			return Assembly{}, viewErr
		}
		_, tail, _ := x.windows(settings, p.Manifest)
		v.recent(tail)
		if bounded := fitTail(settings, x.limit-v.load(v.required).tokens); bounded.TailTokens < settings.TailTokens {
			a, err = resolve(bounded)
			a.Manifest.BoundedTail = true
		}
	}
	return a, err
}

// residentWeight counts projected text and arguments in UTF-8 bytes,
// 16 bytes of framing per row, and model-specific media in tokens.
// Native provider metadata is excluded. The byte wall uses original rows.
func residentWeight(messages []store.Message, cfg Config) (weight, media int, err error) {
	for _, msg := range messages {
		if len(msg.Images)+len(msg.Audio) > 0 {
			if cfg.ProjectMedia != nil {
				msg, err = cfg.ProjectMedia(msg)
				if err != nil {
					return 0, 0, err
				}
			}
			n, err := residentMediaTokens(msg, cfg)
			if err != nil {
				return 0, 0, err
			}
			media += n
			weight += n
		}
		weight += len(msg.Text) + len(msg.Arguments) + 16
		if msg.Role == "user" {
			weight += len(OwnerNotes(msg))
		}
	}
	return weight, media, nil
}

// residentTokens is residentWeight in tokens: a token per three bytes of
// text, media allowances in full. Tail and segment sizes are in these units.
func residentTokens(messages []store.Message, cfg Config) (int, error) {
	weight, media, err := residentWeight(messages, cfg)
	return textTokens(weight-media) + media, err
}

// acceptedFolds reads the folds of an accepted projection and checks that
// they are this conversation's Resident records covering its history from
// the first message to the boundary without gaps. Message IDs are global,
// so adjacency is probed in the conversation's index, one probe per fold.
func (m *Manager) acceptedFolds(ctx context.Context, id string, manifest Manifest) ([]store.SummaryRecord, error) {
	folds := make([]store.SummaryRecord, 0, len(manifest.Folds))
	after := make([]int64, 0, len(manifest.Folds))
	var previous int64
	for _, foldID := range manifest.Folds {
		record, err := m.state.Summary(ctx, foldID)
		if err != nil {
			return nil, fmt.Errorf("resident fold: %w", err)
		}
		if record.ConversationID != id || record.Level < 1 || record.FromID <= previous || record.ThroughID < record.FromID {
			return nil, fmt.Errorf("resident fold %d does not continue the accepted layout", foldID)
		}
		after = append(after, previous)
		previous = record.ThroughID
		folds = append(folds, record)
	}
	if previous != manifest.SummaryThrough {
		return nil, errors.New("resident folds do not end at the accepted boundary")
	}
	next, err := m.state.NextMessageIDs(ctx, id, after)
	if err != nil {
		return nil, err
	}
	for i, f := range folds {
		if next[i] != f.FromID {
			return nil, fmt.Errorf("resident fold %d leaves history uncovered before [m%d]", f.ID, f.FromID)
		}
	}
	return folds, nil
}

// foldable returns the end of the oldest closed segment candidate: the
// complete groups before the newest groups that fit tail (the newest group
// always). The newest owner or parent request may be folded only when its
// body can be shown verbatim beside the folds; otherwise it and everything
// after it stay. Zero means nothing may be folded.
func foldable(active []store.Message, tail int, cfg Config) (int, error) {
	parts, err := groups(active)
	if err != nil || len(parts) < 2 {
		return 0, err
	}
	cfg.TailTokens = tail
	kept, err := tailGroups(active, parts, cfg, residentTokens)
	if err != nil {
		return 0, err
	}
	protected := parts[len(parts)-kept].start
	for i := len(active) - 1; i >= 0; i-- {
		if active[i].Role == "user" && requester(active[i].Source) != "" {
			if _, _, ok := requestBody(active[i]); !ok {
				protected = min(protected, i)
			}
			break
		}
	}
	end := 0
	for _, g := range parts {
		if !g.complete || g.end > protected {
			break
		}
		end = g.end
	}
	return end, nil
}

type foldOutputKey struct{}
type foldCall struct {
	system string
	images json.RawMessage
	limit  int
	model  string
}

// RecordFoldModel records the provider's reported model for this synchronous
// summarizer call. An alias is attribution, not proof of a fallback.
func RecordFoldModel(ctx context.Context, served string) string {
	call := ctx.Value(foldOutputKey{}).(*foldCall)
	if served != "" {
		call.model += "→" + served
	}
	return call.model
}

// FoldOutputLimit is the output allowance, in tokens, of the fold or merge
// call whose context it is given: the fold's cap in UTF-8 bytes, which is at
// least its token count. Zero for every other call.
func FoldOutputLimit(ctx context.Context) int {
	call, _ := ctx.Value(foldOutputKey{}).(*foldCall)
	if call == nil {
		return 0
	}
	return call.limit
}

// Clock renders a source time in the host's zone.
func Clock(ns int64) string {
	return time.Unix(0, ns).Local().Format("Mon 2006-01-02 15:04 MST (UTC-07:00)")
}

// since renders a positive interval in whole minutes.
func since(d time.Duration) string {
	minutes := int(d / time.Minute)
	switch {
	case minutes < 1:
		return "under a minute"
	case minutes < 60:
		return fmt.Sprintf("%dm", minutes)
	case minutes < 24*60:
		return fmt.Sprintf("%dh %dm", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%dd %dh", minutes/(24*60), minutes%(24*60)/60)
}

// withEventTimes returns history with a host time line after the text of each
// input row: its source time, and the intervals since the owner's previous
// message here and since the previous assistant turn. Everything comes from
// stored times, so a rebuild or retry renders the same text.
func withEventTimes(history []store.Message, before carry) []store.Message {
	shown := append([]store.Message(nil), history...)
	for i, msg := range history {
		if msg.Role == "user" && msg.CreatedNS != 0 {
			at := time.Unix(0, msg.CreatedNS)
			line := "\n[host time] " + Clock(msg.CreatedNS)
			if before.owner != 0 {
				line += "; " + since(at.Sub(time.Unix(0, before.owner))) + " after the owner's previous message here"
			}
			if before.turn != 0 {
				line += "; " + since(at.Sub(time.Unix(0, before.turn))) + " after your previous turn"
			}
			if msg.ID > 0 {
				line += fmt.Sprintf("; [m%d]", msg.ID)
			}
			shown[i].Text += line
		}
		before.see(msg)
	}
	return shown
}
