package context

import (
	"crypto/sha256"
	"fmt"
	"math"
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
