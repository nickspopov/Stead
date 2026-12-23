package harness

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MaxEntries       = 100
	MaxEntryChars    = 8000
	MaxDocumentBytes = 64 * 1024
)

// Service is daemon-owned: create one service for a StateStore. Its lock serializes
// read/modify/write operations; PutState atomically commits the whole scoped state.
type Service struct {
	store  StateStore
	skills SkillResolver
	mu     sync.Mutex
}

type View struct {
	service *Service
	key     string
	global  bool
}
type document struct {
	Schema  int     `json:"schema"`
	Entries []Entry `json:"entries"`
	// Refinements is a retired field still present in older documents; it is ignored.
	Refinements json.RawMessage `json:"refinements,omitempty"`
	Goal        *Goal           `json:"goal,omitempty"`
}

func New(store StateStore, skills SkillResolver) (*Service, error) {
	if store == nil {
		return nil, errors.New("harness: state store required")
	}
	return &Service{store: store, skills: skills}, nil
}

func (s *Service) View(sessionID string, global bool) (*View, error) {
	if strings.TrimSpace(sessionID) == "" || len(sessionID) > 256 || strings.ContainsRune(sessionID, 0) {
		return nil, errors.New("harness: explicit session ID required")
	}
	sum := sha256.Sum256([]byte(sessionID))
	key := "session/" + hex.EncodeToString(sum[:])
	if global {
		key = "global"
	}
	return &View{service: s, key: "harness/v1/" + key, global: global}, nil
}

func newID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}
func validID(id string) bool {
	if id == "" || len(id) > 100 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
func validText(s string, limit int) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= limit
}
func validEntry(e Entry) error {
	if !validID(e.ID) || strings.TrimSpace(e.Title) == "" || !validText(e.Title, 200) || !validText(e.Path, 200) {
		return errors.New("harness: invalid entry ID, title, or path")
	}
	if e.Kind != Subagent && (e.Model != "" || e.Thinking != "" || e.CWD != "" || e.Memory != "" || e.CacheRetention != "") {
		return errors.New("harness: model, thinking, cwd, memory and cacheRetention belong to subagent entries only")
	}
	switch e.Kind {
	case Prompt, Subagent:
		if strings.TrimSpace(e.Content) == "" || !validText(e.Content, MaxEntryChars) || e.SkillReference != "" {
			return errors.New("harness: prompt/subagent requires bounded content and no skill reference")
		}
		if !validText(e.Model, 200) || !validText(e.Thinking, 50) || e.CWD != "" && (!filepath.IsAbs(e.CWD) || !validText(e.CWD, 4096)) {
			return errors.New("harness: subagent model, thinking or cwd invalid; cwd must be absolute")
		}
		if e.Memory != "" && e.Memory != "full" && e.Memory != "none" {
			return errors.New("harness: subagent memory must be full or none")
		}
		if e.CacheRetention != "" && e.CacheRetention != "none" && e.CacheRetention != "short" && e.CacheRetention != "long" {
			return errors.New("harness: subagent cacheRetention must be none, short or long")
		}
	case Skill:
		if e.Content != "" || strings.TrimSpace(e.SkillReference) == "" || !validText(e.SkillReference, 200) {
			return errors.New("harness: skill requires reference only; use installed skill service for source")
		}
	default:
		return errors.New("harness: unsupported entry kind; durable facts use memory API")
	}
	return nil
}

// readEntries validates the entire authoritative scoped state before exposing it.
// Unknown fields, malformed state, or exceeded bounds fail closed rather than resetting.
func (v *View) readEntries(ctx context.Context) (document, string, error) {
	data, err := v.service.store.GetState(ctx, v.key)
	if err != nil {
		return document{}, "", err
	}
	if data == nil {
		data = []byte(`{"schema":1,"entries":[]}`)
	}
	if len(data) > MaxDocumentBytes {
		return document{}, "", errors.New("harness: state document exceeds byte limit")
	}
	var d document
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&d); err != nil {
		return d, "", fmt.Errorf("harness: invalid state: %w", err)
	}
	if !json.Valid(data) {
		return d, "", errors.New("harness: invalid state JSON")
	}
	if d.Schema != 1 || len(d.Entries) > MaxEntries {
		return d, "", errors.New("harness: invalid schema or document bounds")
	}
	seen := map[string]bool{}
	for _, e := range d.Entries {
		if err = validEntry(e); err != nil {
			return d, "", err
		}
		if seen[e.ID] || e.Version < 1 || e.CreatedAt.IsZero() || e.UpdatedAt.IsZero() {
			return d, "", errors.New("harness: invalid entry metadata")
		}
		seen[e.ID] = true
	}
	if d.Goal != nil {
		g := d.Goal
		if v.global || !validID(g.ID) || strings.TrimSpace(g.Objective) == "" || !validText(g.Objective, MaxEntryChars) || g.TokenBudget < 0 || g.TokensUsed < 0 || g.Turns < 0 || (g.Status != "active" && g.Status != "completed" && g.Status != "cancelled") || g.CreatedAt.IsZero() || (g.Status == "completed" && g.CompletedAt == nil) || (g.Status == "cancelled" && g.CancelledAt == nil) || (g.Status != "completed" && g.CompletedAt != nil) || (g.Status != "cancelled" && g.CancelledAt != nil) {
			return d, "", errors.New("harness: invalid persisted goal")
		}
	}
	sum := sha256.Sum256(data)
	return d, hex.EncodeToString(sum[:]), nil
}

func (v *View) writeEntries(ctx context.Context, d document, revision string) error {
	data, err := v.encodeEntries(ctx, d, revision)
	if err != nil {
		return err
	}
	return v.service.store.PutState(ctx, v.key, data)
}

// ErrFull: the goal and the entries of a scope together exceed MaxDocumentBytes.
var ErrFull = fmt.Errorf("the goal and the harness entries together exceed %d bytes", MaxDocumentBytes)

// encodeEntries checks d against its bounds and revision and returns what to store.
func (v *View) encodeEntries(ctx context.Context, d document, revision string) (json.RawMessage, error) {
	// One daemon-owned Service serializes all mutations. Recheck the content hash
	// to detect unsupported out-of-band writes instead of knowingly overwriting them.
	_, current, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	if current != revision {
		return nil, ErrConflict
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxDocumentBytes {
		return nil, ErrFull
	}
	return data, nil
}

func (v *View) List(ctx context.Context) ([]Entry, error) {
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, _, err := v.readEntries(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(d.Entries, func(i, j int) bool { return d.Entries[i].ID < d.Entries[j].ID })
	return d.Entries, nil
}
func (v *View) Get(ctx context.Context, id string) (Entry, error) {
	entries, err := v.List(ctx)
	if err != nil {
		return Entry{}, err
	}
	for _, e := range entries {
		if e.ID == id {
			return e, nil
		}
	}
	return Entry{}, ErrNotFound
}
func (v *View) resolve(ctx context.Context, e Entry) error {
	if err := validEntry(e); err != nil {
		return err
	}
	if e.Kind == Skill {
		if v.service.skills == nil {
			return errors.New("harness: skill service unavailable")
		}
		return v.service.skills.ValidateReference(ctx, e.SkillReference)
	}
	return nil
}
func (v *View) Create(ctx context.Context, e Entry) (Entry, error) {
	if e.ID == "" {
		id, err := newID()
		if err != nil {
			return Entry{}, err
		}
		e.ID = id
	}
	if err := v.resolve(ctx, e); err != nil {
		return Entry{}, err
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return Entry{}, err
	}
	if len(d.Entries) >= MaxEntries {
		return Entry{}, errors.New("harness: entry limit reached")
	}
	for _, old := range d.Entries {
		if old.ID == e.ID {
			return Entry{}, ErrConflict
		}
	}
	e.Version = 1
	e.CreatedAt = time.Now().UTC()
	e.UpdatedAt = e.CreatedAt
	d.Entries = append(d.Entries, e)
	if err = v.writeEntries(ctx, d, revision); err != nil {
		return Entry{}, err
	}
	return e, nil
}
func (v *View) Update(ctx context.Context, e Entry, expectedVersion int) (Entry, error) {
	if err := v.resolve(ctx, e); err != nil {
		return Entry{}, err
	}
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return Entry{}, err
	}
	for i, old := range d.Entries {
		if old.ID != e.ID {
			continue
		}
		if expectedVersion != old.Version || e.Kind != old.Kind {
			return Entry{}, ErrConflict
		}
		e.Version = old.Version + 1
		e.CreatedAt = old.CreatedAt
		e.UpdatedAt = time.Now().UTC()
		d.Entries[i] = e
		if err = v.writeEntries(ctx, d, revision); err != nil {
			return Entry{}, err
		}
		return e, nil
	}
	return Entry{}, ErrNotFound
}
func (v *View) Delete(ctx context.Context, id string, expectedVersion int) error {
	v.service.mu.Lock()
	defer v.service.mu.Unlock()
	d, revision, err := v.readEntries(ctx)
	if err != nil {
		return err
	}
	for i, e := range d.Entries {
		if e.ID != id {
			continue
		}
		if expectedVersion != e.Version {
			return ErrConflict
		}
		d.Entries = append(d.Entries[:i], d.Entries[i+1:]...)
		return v.writeEntries(ctx, d, revision)
	}
	return ErrNotFound
}

type Hit struct {
	Entry Entry `json:"entry"`
	Score int   `json:"score"`
}

func (v *View) Search(ctx context.Context, query string, kind Kind, limit int) ([]Hit, error) {
	if strings.TrimSpace(query) == "" || !validText(query, 1000) || limit < 1 || limit > 100 {
		return nil, errors.New("harness: nonempty query and limit 1..100 required")
	}
	if kind != "" && kind != Prompt && kind != Skill && kind != Subagent {
		return nil, errors.New("harness: invalid kind")
	}
	entries, err := v.List(ctx)
	if err != nil {
		return nil, err
	}
	hits := []Hit{}
	terms := strings.Fields(strings.ToLower(query))
	for _, e := range entries {
		if kind != "" && kind != e.Kind {
			continue
		}
		score := 0
		for _, term := range terms {
			if strings.Contains(strings.ToLower(e.Title), term) {
				score += 3
			}
			if strings.Contains(strings.ToLower(e.Content+" "+e.Path+" "+e.SkillReference), term) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, Hit{e, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}
func (v *View) Overview(ctx context.Context, limit int) (string, error) {
	if limit < 1 || limit > MaxEntries {
		return "", errors.New("harness: overview limit must be 1..100")
	}
	entries, err := v.List(ctx)
	if err != nil {
		return "", err
	}
	scope := "local"
	if v.global {
		scope = "global"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Harness scope: %s; entries: %d\n", scope, len(entries))
	for i, e := range entries {
		if i == limit {
			fmt.Fprintf(&b, "%d more entries omitted\n", len(entries)-limit)
			break
		}
		fmt.Fprintf(&b, "[%s:%s] %s: %s (v%d)\n", scope, e.ID, e.Kind, e.Title, e.Version)
	}
	return b.String(), nil
}
