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

// ErrContextSize: the model has no such size to choose.
var ErrContextSize = errors.New("context size not available")

// ContextSizes decides the context window of each model of one agent. The
// standard size is the catalog's. The maximum is the provider's published one,
// read by Refresh and kept in memory. A nil *ContextSizes has only standard sizes.
type ContextSizes struct {
	catalog []Model // the models whose size Stead decides, with standard sizes
	lookup  func(context.Context) (map[string]int, error)
	turn    chan struct{} // held by the one lookup being made

	mu        sync.RWMutex
	manual    map[string]int // config.json contextWindows: literal sizes, which win
	chosen    map[string]int // config.json contextMax: the maximum when it was chosen
	published map[string]int // the last valid size of each model
	checked   time.Time      // the last answer; zero before the first
}

// NewContextSizes takes the agent's contextWindows and contextMax, by
// "provider/model", and the startup catalog. Models of the CLI providers have
// no size to choose: the CLI keeps its own context.
func NewContextSizes(manual, chosen map[string]int, catalog []Model, lookup func(context.Context) (map[string]int, error)) *ContextSizes {
	s := &ContextSizes{lookup: lookup, turn: make(chan struct{}, 1), manual: map[string]int{}, chosen: map[string]int{}, published: map[string]int{}}
	maps.Copy(s.manual, manual)
	maps.Copy(s.chosen, chosen)
	for _, m := range catalog {
		if !m.OwnsContext && m.Provider != ClaudeCLIProvider && m.Provider != AgyProvider {
			s.catalog = append(s.catalog, m)
		}
	}
	return s
}

// Window is the size that replaces the catalog's for provider/model; 0 keeps
// it. A hand-made size is literal, also for an agy transcript; claude-cli takes none.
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
	if m := s.model(key); m != nil && s.chosen[key] > 0 {
		return s.maximum(m)
	}
	return 0
}

func (s *ContextSizes) model(key string) *Model {
	for i, m := range s.catalog {
		if key == m.Provider+"/"+m.ID {
			return &s.catalog[i]
		}
	}
	return nil
}

// maximum is the published size of m, else the one stored with the choice; 0
// when that is not larger than the standard size. So whatever the provider
// answers, a chosen maximum never gives a run less than the standard size.
func (s *ContextSizes) maximum(m *Model) int {
	key := m.Provider + "/" + m.ID
	size := s.published[key]
	if size == 0 {
		size = s.chosen[key]
	}
	if size <= m.ContextWindow {
		return 0
	}
	return size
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
// maxAge. A failure, and a model missing from an answer, or with an unusable size,
// keep the last one.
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
	fresh := !s.checked.IsZero() && time.Since(s.checked) < maxAge
	s.mu.RUnlock()
	if fresh {
		return nil
	}
	published, err := s.lookup(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	for _, m := range s.catalog {
		key := m.Provider + "/" + m.ID
		// Less than the standard size is no size of this model: another unit or a placeholder.
		if size := published[key]; size >= m.ContextWindow {
			s.published[key] = size
		}
	}
	s.checked = time.Now()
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

// Choices lists the models whose size Stead decides.
func (s *ContextSizes) Choices() []ContextChoice {
	choices := []ContextChoice{}
	if s == nil {
		return choices
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.catalog {
		m := &s.catalog[i]
		c := ContextChoice{Provider: m.Provider, Model: m.ID, Current: m.ContextWindow, Standard: m.ContextWindow}
		if window := s.window(m.Provider + "/" + m.ID); window > 0 {
			c.Current = window
		}
		if c.Maximum = s.maximum(m); c.Maximum > 0 {
			c.PriceAbove, c.PriceNote = priceNote(m.PriceTiers, c.Maximum)
		}
		choices = append(choices, c)
	}
	return choices
}

// Choose gives provider/model its maximum or its standard size; either
// replaces a hand-made size. It asks no provider. save stores the maximum, or
// 0 for the standard size, and runs first: when it fails nothing changes.
func (s *ContextSizes) Choose(provider, model string, maximum bool, save func(maximum int) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := provider + "/" + model
	m := s.model(key)
	if m == nil {
		return fmt.Errorf("%w: %s is not a model whose context size Stead sets", ErrContextSize, key)
	}
	size := 0
	if maximum {
		if size = s.maximum(m); size == 0 {
			return fmt.Errorf("%w: no larger size of %s is known; it needs a sign-in to the provider and a connection", ErrContextSize, key)
		}
	}
	if err := save(size); err != nil {
		return err
	}
	delete(s.manual, key)
	delete(s.chosen, key)
	if size > 0 {
		s.chosen[key] = size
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
