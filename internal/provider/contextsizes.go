package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PriceTier is the price of a request with more than Above input tokens, as
// factors of the model's base price.
type PriceTier struct {
	Above  int     `json:"above"`
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// ContextSizes reads the largest context window of each model, by
// "provider/model", as its provider publishes it. It makes no model request.
func (b *Bridge) ContextSizes(ctx context.Context) (map[string]int, error) {
	raw, err := b.request(ctx, "contextSizes", nil)
	if err != nil {
		return nil, err
	}
	var listed []struct {
		Provider, ID string
		Maximum      int
	}
	if json.Unmarshal(raw, &listed) != nil {
		return nil, errors.New("provider bridge returned invalid context sizes")
	}
	sizes := map[string]int{}
	for _, m := range listed {
		if m.Provider != "" && m.ID != "" && m.Maximum > 0 {
			sizes[m.Provider+"/"+m.ID] = m.Maximum
		}
	}
	if len(sizes) == 0 {
		return nil, errors.New("provider bridge returned no context sizes")
	}
	return sizes, nil
}

// ContextSizes decides the context window of each model of one agent. The
// standard size is the catalog's. The maximum is the provider's published one,
// read by Refresh and kept in memory. A nil *ContextSizes has only standard sizes.
type ContextSizes struct {
	lookup func(context.Context) (map[string]int, error)
	turn   chan struct{} // held by the one lookup being made

	mu        sync.RWMutex
	manual    map[string]int // config.json contextWindows: literal sizes, which win
	chosen    map[string]int // config.json contextMax: the maximum when it was chosen
	published map[string]int // the last answer; nil before the first
	checked   time.Time      // when it was read
}

// NewContextSizes takes the agent's contextWindows and contextMax, by "provider/model".
func NewContextSizes(manual, chosen map[string]int, lookup func(context.Context) (map[string]int, error)) *ContextSizes {
	s := &ContextSizes{lookup: lookup, turn: make(chan struct{}, 1), manual: maps.Clone(manual), chosen: maps.Clone(chosen)}
	if s.manual == nil {
		s.manual = map[string]int{}
	}
	if s.chosen == nil {
		s.chosen = map[string]int{}
	}
	return s
}

// Window is the size that replaces the catalog's for provider/model; 0 keeps
// it. A chosen maximum follows the published one. claude-cli takes no size.
func (s *ContextSizes) Window(provider, model string) int {
	if s == nil || provider == ClaudeCLIProvider {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.window(provider + "/" + model)
}

func (s *ContextSizes) window(key string) int {
	if manual := s.manual[key]; manual > 0 {
		return manual
	}
	if s.chosen[key] == 0 {
		return 0
	}
	return s.maximum(key)
}

// maximum is the published size, else the one stored with the choice.
func (s *ContextSizes) maximum(key string) int {
	if published := s.published[key]; published > 0 {
		return published
	}
	return s.chosen[key]
}

// Apply returns catalog with the sizes the next run uses. An agy size bounds
// only a replayed transcript, so agy models keep the catalog's.
func (s *ContextSizes) Apply(catalog []Model) []Model {
	out := append([]Model(nil), catalog...)
	for i, m := range out {
		if window := s.Window(m.Provider, m.ID); window > 0 && !m.OwnsContext {
			out[i].ContextWindow = window
		}
	}
	return out
}

// Refresh reads the published sizes unless the last answer is younger than
// maxAge. A failure keeps the last answer.
func (s *ContextSizes) Refresh(ctx context.Context, maxAge time.Duration) error {
	if s == nil || s.lookup == nil {
		return nil
	}
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.RLock()
	fresh := s.published != nil && time.Since(s.checked) < maxAge
	s.mu.RUnlock()
	if fresh {
		return nil
	}
	published, err := s.lookup(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.published, s.checked = published, time.Now()
	s.mu.Unlock()
	return nil
}

// ContextChoice is a model with the sizes one agent can give it.
type ContextChoice struct {
	Provider, Model string
	// Current is the size of the next run; it is neither Standard nor Maximum
	// for a hand-made size.
	Current, Standard int
	// Maximum is 0 when no larger size than Standard is known: no choice.
	Maximum int
	// PriceAbove is the number of input tokens above which a request costs more
	// per token, 0 when no size below Maximum does; PriceNote says how much.
	PriceAbove int
	PriceNote  string
}

// Choices lists the models of catalog (with standard sizes) whose size Stead
// decides, all but the CLI providers'.
func (s *ContextSizes) Choices(catalog []Model) []ContextChoice {
	choices := []ContextChoice{}
	if s == nil {
		return choices
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range catalog {
		if m.OwnsContext || m.Provider == ClaudeCLIProvider {
			continue
		}
		key := m.Provider + "/" + m.ID
		c := ContextChoice{Provider: m.Provider, Model: m.ID, Current: m.ContextWindow, Standard: m.ContextWindow}
		if window := s.window(key); window > 0 {
			c.Current = window
		}
		if maximum := s.maximum(key); maximum > c.Standard {
			c.Maximum = maximum
			c.PriceAbove, c.PriceNote = priceNote(m.PriceTiers, maximum)
		}
		choices = append(choices, c)
	}
	return choices
}

// Choose makes maximum the choice of provider/model, or the standard size when
// it is 0; either replaces a hand-made size. save stores it first.
func (s *ContextSizes) Choose(provider, model string, maximum int, save func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := save(); err != nil {
		return err
	}
	key := provider + "/" + model
	delete(s.manual, key)
	delete(s.chosen, key)
	if maximum > 0 {
		s.chosen[key] = maximum
	}
	return nil
}

// SizeLabel writes a token count as 272k or 1M.
func SizeLabel(tokens int) string {
	if tokens >= 1_000_000 {
		return strings.TrimSuffix(strconv.FormatFloat(float64(tokens)/1_000_000, 'f', 1, 64), ".0") + "M"
	}
	return strconv.Itoa((tokens+500)/1000) + "k"
}

// priceNote says what requests cost in the higher price tiers that start below
// maximum, and where the first one starts.
func priceNote(tiers []PriceTier, maximum int) (above int, note string) {
	var notes []string
	for _, t := range tiers {
		if t.Above >= maximum || t.Input <= 1 && t.Output <= 1 {
			continue
		}
		if above == 0 || t.Above < above {
			above = t.Above
		}
		notes = append(notes, fmt.Sprintf("Above %s input tokens, API prices are %s× for input and %s× for output.", SizeLabel(t.Above), factor(t.Input), factor(t.Output)))
	}
	return above, strings.Join(notes, " ")
}

func factor(f float64) string {
	s := strconv.FormatFloat(f, 'f', 2, 64)
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
}
