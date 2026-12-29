package context

import (
	"crypto/sha256"
	"fmt"
	"math"
	"slices"

	"github.com/nickspopov/stead/internal/context/resolution"
)

// A prompt count includes the system, tool and framing. We can't subtract
// the old system's exact cost. Fingerprint blocks so a small insertion pays
// for the changed span, not the whole suffix. Never persist the prompt.
const systemBlock = 512

// At most 8 KiB of SHA-256 digests. Merge the final partial block into
// its neighbor rather than fingerprinting a short, guessable suffix.
func (m *systemMeasure) blockSize() int { return max(systemBlock, (m.Bytes+255)/256) }
func (m *systemMeasure) count() int     { return m.Bytes / m.blockSize() }
func (m *systemMeasure) length(i int) int {
	if i == m.count()-1 {
		return m.Bytes - i*m.blockSize()
	}
	return m.blockSize()
}

type systemMeasure struct {
	Mode   string `json:"mode"`
	Bytes  int    `json:"bytes"`
	Blocks []byte `json:"blocks"`
}

func measureSystem(cfg Config, text string) *systemMeasure {
	// Change the domain for incompatible tool schemas or block formats.
	mode := sha256.Sum256([]byte("python_repl:v1\x00" + cfg.Model + "\x00" + cfg.Thinking + "\x00" + cfg.ToolDescription))
	m := &systemMeasure{Mode: fmt.Sprintf("%x", mode), Bytes: len(text)}
	for i := range m.count() {
		n := m.length(i)
		h := sha256.Sum256([]byte(text[:n]))
		m.Blocks = append(m.Blocks, h[:]...)
		text = text[n:]
	}
	return m
}

// Match disjoint whole blocks from both ends, even when offsets moved.
func (m *systemMeasure) changedBytes(text string) int {
	left, right := 0, len(m.Blocks)/sha256.Size
	matches := func(i int, block string) bool {
		return sha256.Sum256([]byte(block)) == [sha256.Size]byte(m.Blocks[i*sha256.Size:])
	}
	for left < right {
		n := m.length(left)
		if len(text) < n || !matches(left, text[:n]) {
			break
		}
		text = text[n:]
		left++
	}
	for left < right {
		right--
		n := m.length(right)
		if len(text) < n || !matches(right, text[len(text)-n:]) {
			break
		}
		text = text[:len(text)-n]
	}
	return len(text)
}

func (c *residentChoice) calibrate(p projection, cfg Config, system string) {
	last := p.Manifest
	in, r := &c.input, last.Resolution
	if in.Prior == nil || r == nil || len(last.HistoryIDs) == 0 || r.Model == "" || r.Model != cfg.Model || r.PromptTokens <= 0 || last.PromptVersion != cfg.PromptVersion {
		return
	}
	old := last.Budget
	sent := 0
	for i := range c.sent {
		sent += c.index.rows[i].media
	}
	if old.MediaTokens != sent {
		return // priced differently, for another model or by another release
	}
	c.priorSystemBytes = len(system)
	if m := p.Measure; m != nil {
		if m.Bytes < systemBlock || m.Bytes > old.ByteInputTokens-old.MediaTokens || m.count()*sha256.Size != len(m.Blocks) {
			return
		}
		c.priorSystemBytes = m.Bytes
		if r.Prefix != c.prefix {
			// No deletion credit. Allow one token per byte across the two
			// boundary blocks, then use the normal text rate for bulk additions.
			changed := m.changedBytes(system)
			edge := min(changed, 2*systemBlock)
			c.extra = edge + textTokens(changed-edge+2)
			in.Budget.FixedTokens = textTokens(m.Bytes+2) + c.extra
		}
	} else if r.Prefix != c.prefix {
		// Old receipts prove only exact matches.
		return
	}
	c.prompt = r.PromptTokens
	c.priceSafely(old)
	// The cut selects text: take the media out of the report. Keep unexplained
	// costs (including tools) fixed across cuts. Discount only old raw text,
	// never new rows or newly exposed sources.
	delta := c.prompt - textTokens(old.ByteInputTokens-old.MediaTokens) - old.MediaTokens
	if delta >= 0 {
		in.Budget.FixedTokens += delta
		return
	}
	raw := 0
	for _, l := range in.Leaves[:len(in.Prior.Leaves)] {
		if in.Prior.Leaves[l.ID].Level == 0 {
			raw += l.Tokens
		}
	}
	if raw == 0 {
		return
	}
	scale := float64(max(1, raw+delta)) / float64(raw)
	for i, l := range in.Leaves[:len(in.Prior.Leaves)] {
		if in.Prior.Leaves[l.ID].Level == 0 {
			in.Leaves[i].Tokens = max(1, int(math.Round(float64(l.Tokens)*scale)))
		}
	}
}

// The estimate has two prices for the same rows. The expected one, on
// in.Leaves, takes the last report as text plus media as estimated and selects
// text for the configured budget. The safe one guards the model's limit: never
// below the last report plus all it did not cover. The report may have charged
// less for media than estimated, so what leaves is credited only with the part
// that text does not explain, and text that vanishes from a row that stays (a
// label) is not credited at all.

// priceSafely sets the safe prices from the accepted request old.
func (c *residentChoice) priceSafely(old Budget) {
	in, rows := &c.input, c.index.rows
	text := textTokens(old.ByteInputTokens - old.MediaTokens)
	c.charged = old.MediaTokens
	c.explained = min(c.charged, max(0, c.prompt-text))
	c.safeFixed = in.Budget.FixedTokens
	covered, raw := make([]bool, len(rows)), 0
	for i, l := range in.Leaves {
		if p, ok := in.Prior.Leaves[l.ID]; ok && p.Level == 0 {
			covered[i] = true
			if c.sent[i] {
				c.hidden[i] = textTokens(rows[i].label + 2)
			} else {
				c.safe[i], c.hidden[i] = textTokens(rows[i].bytes+rows[i].label+2), 0
			}
			raw += c.safe[i]
		}
	}
	unexplained := c.prompt - c.explained - text
	if unexplained >= 0 {
		c.safeFixed += unexplained
		return
	}
	scale := float64(max(1, raw+unexplained)) / float64(max(1, raw))
	for i := range rows {
		if covered[i] {
			c.safe[i] = max(1, int(math.Ceil(float64(c.safe[i])*scale)))
		}
	}
}

// spreadSurplus is the way out when no layout fits by either price. What the
// report charged beyond the estimates is normally kept fixed, because it can be
// tools and framing. If it is dense text instead, or the window became smaller,
// no fold could ever lower it and every run would fail. Spread over the messages
// and folds of that request it keeps the request's own price, and what is folded
// or merged takes its part along. It reports whether there was anything to spread.
func (c *residentChoice) spreadSurplus(last Manifest) bool {
	in := &c.input
	text := textTokens(last.Budget.ByteInputTokens - last.Budget.MediaTokens)
	surplus := c.safeFixed - textTokens(c.priorSystemBytes+2) - c.extra
	if c.prompt == 0 || surplus <= 0 || text <= 0 {
		return false
	}
	spread := 0
	part := func(tokens int) int {
		n := min(int(int64(surplus)*int64(tokens)/int64(text)), surplus-spread)
		spread += n
		return n
	}
	for i, l := range in.Leaves {
		if p, ok := in.Prior.Leaves[l.ID]; ok && p.Level == 0 {
			c.safe[i] += part(textTokens(c.index.rows[i].bytes + 2))
		}
		in.Leaves[i].Tokens = c.leaf(i)
	}
	for _, id := range last.Folds {
		s := c.records[id]
		s.RecallTokens += part(s.RecallTokens)
		c.records[id] = s
	}
	for i, s := range in.Summaries {
		in.Summaries[i] = c.records[s.ID]
	}
	c.safeFixed -= spread
	in.Budget.FixedTokens = c.safeFixed
	return spread > 0
}

// hopeless reports that no layout can be accepted, whatever is folded: the
// fixed cost and the protected rows alone are over grace by the price that
// selects, or over the model's limit by the safe one, which needs a surplus from
// the report. A token per row allows for rounding.
func (c *residentChoice) hopeless(grace int) bool {
	expected, safe := c.input.Budget.FixedTokens, c.safeFixed+c.safeMedia(c.view, c.view.required)
	for i, l := range c.input.Leaves {
		if !l.Protected {
			continue
		}
		expected += max(0, l.Tokens-c.hidden[i]-1)
		safe += max(0, c.safe[i]-1)
	}
	surplus := c.prompt > 0 && c.safeFixed > textTokens(c.priorSystemBytes+2)+c.extra
	return expected > grace || surplus && safe > c.index.limit
}

// safeText is the safe price of a selection's text, with a label for the media
// that v leaves out. It is never below what render then charges.
func (c *residentChoice) safeText(result resolution.Result, v *mediaView) int {
	total := c.safeFixed
	for _, u := range result.Units {
		if u.Summary {
			total += c.records[u.ID].RecallTokens
		} else {
			i := c.index.position(u.ID)
			total += c.safe[i]
			if !slices.Contains(v.live, i) {
				total += c.hidden[i]
			}
		}
	}
	return total
}

// safeMedia is the safe price of the media of v that of selects.
func (c *residentChoice) safeMedia(v *mediaView, of func(int) bool) int {
	if c.prompt == 0 {
		return v.load(of).tokens
	}
	added, retained := 0, 0
	for _, i := range v.live {
		switch {
		case !of(i):
		case c.sent[i]:
			retained += c.index.rows[i].media
		default:
			added += c.index.rows[i].media
		}
	}
	return added + max(0, c.explained-(c.charged-retained))
}

// leaf is the safe price at which row i is selected: with its media if they must
// be sent, which the ceiling allows for, else with them or their label,
// whichever is cheaper.
func (c *residentChoice) leaf(i int) int {
	switch {
	case !slices.Contains(c.view.live, i):
		return c.safe[i] + c.hidden[i]
	case c.view.required(i):
		return c.safe[i]
	}
	return c.safe[i] + min(c.hidden[i], c.index.rows[i].media)
}

// selectSafely makes the next selection use the safe prices, up to ceiling for
// text. It reports whether that can still find another layout.
func (c *residentChoice) selectSafely(ceiling int) bool {
	in := &c.input
	in.Budget.FixedTokens = c.safeFixed
	for i := range in.Leaves {
		in.Leaves[i].Tokens = c.leaf(i)
	}
	in.Budget.MaxTokens = ceiling
	return ceiling > in.Budget.FixedTokens
}
