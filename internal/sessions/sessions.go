// Package sessions owns metadata for independently named root conversations.
// History, task execution, providers, and process cleanup remain host-owned.
package sessions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/store"
)

const CatalogKey = "sessions/v1/catalog"

// deletedKey plus an ID holds a deleted entry that left the full catalog.
const deletedKey = "sessions/v1/deleted/"

// MaxSessions limits the sessions that exist. Together with MaxCatalogBytes it
// also bounds the stored catalog, deleted entries included: earlier releases
// refuse to open a larger one.
const MaxSessions = 1000
const MaxCatalogBytes = 1024 * 1024

var (
	ErrNotFound  = errors.New("sessions: not found")
	ErrNameTaken = errors.New("sessions: name already exists")
	ErrDeleting  = errors.New("sessions: deletion in progress")
	ErrDeleted   = errors.New("sessions: deleted")
	// ErrInvalidName: empty, padded, control characters or over 100 runes.
	ErrInvalidName = errors.New("sessions: invalid name")
	// ErrResident: the Resident root is never deleted and runs only on
	// residentProviders. Rename and model changes also need it On (store.ErrResidentNotOn).
	ErrResident = errors.New("sessions: not allowed for the resident")
)

var residentProviders = map[string]bool{"anthropic": true, "openai-codex": true}

// Store mutations must atomically publish state and create or purge the existing
// conversation. Delete must purge history and session-owned operational state;
// writing catalog state alone does not satisfy this contract.
type Store interface {
	GetState(context.Context, string) (json.RawMessage, error)
	PutState(context.Context, string, json.RawMessage) error
	CreateConversationWithState(context.Context, string, string, json.RawMessage, bool, map[string]json.RawMessage) error
	ConversationBackground(context.Context, string) (bool, error)
	BackgroundConversations(context.Context) (map[string]bool, error)
	DeleteConversationWithState(context.Context, string, string, json.RawMessage) error
	CreateResidentWithState(context.Context, string, string, json.RawMessage, store.ResidentSettings) error
	// PutSessionState writes the catalog for a change to one root and refuses
	// with store.ErrResidentNotOn while that root is a Resident not On.
	PutSessionState(context.Context, string, string, json.RawMessage) error
	// Resident returns store.ErrNotFound for every conversation but the Resident.
	Resident(context.Context, string) (store.ResidentState, error)
}

type Selection struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking,omitempty"`
}

type CreateOptions struct {
	// ID optionally fixes the new root's ID (32 lowercase hex), so a host can
	// durably record it before Create and recover an interrupted create by ID.
	ID         string `json:"id,omitempty"`
	CreatorID  string `json:"creator_id,omitempty"`
	Name       string `json:"name"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Thinking   string `json:"thinking,omitempty"`
	CWD        string `json:"cwd,omitempty"`
	Background bool   `json:"background,omitempty"`
	// States, when set, returns further states that a new root (not a
	// Resident) starts with, or why the selection cannot have them.
	States func(id string, selection Selection) (map[string]json.RawMessage, error) `json:"-"`
}

type Session struct {
	CreatorID  string    `json:"creator_id,omitempty"`
	ID         string    `json:"id"`
	Name       string    `json:"name,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Model      string    `json:"model,omitempty"`
	Thinking   string    `json:"thinking,omitempty"`
	CWD        string    `json:"cwd,omitempty"`
	Background bool      `json:"background,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Config struct {
	Store Store
	// Resolve binds and validates the actual supported provider/model/reasoning.
	Resolve func(context.Context, Selection) (Selection, error)
	// BeforeDelete, when set, may refuse a deletion before anything changes.
	// It is called with the catalog locked and must not reenter the service.
	BeforeDelete func(context.Context, string) error
	// Cleanup must be idempotent and prevent new admissions for this root and its
	// descendants. Stop ordinary shells; persistent shells intentionally survive.
	Cleanup func(context.Context, string) error
}

// One daemon-owned Service serializes the home catalog. Other writers of this
// state key and multiple Service instances for the same home are unsupported.
type Service struct {
	config Config
	mu     sync.Mutex
}

type catalog struct {
	Schema   int       `json:"schema"`
	Sessions []Session `json:"sessions"`
}

func New(config Config) (*Service, error) {
	if config.Store == nil || config.Resolve == nil || config.Cleanup == nil {
		return nil, errors.New("sessions: store, resolver and cleanup are required")
	}
	return &Service{config: config}, nil
}

func validName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

func validSelection(s Selection) bool {
	for _, text := range []string{s.Provider, s.Model} {
		if strings.TrimSpace(text) != text || text == "" || len(text) > 256 || !utf8.ValidString(text) {
			return false
		}
		for _, r := range text {
			if unicode.IsControl(r) {
				return false
			}
		}
	}
	if len(s.Thinking) > 32 || !utf8.ValidString(s.Thinking) {
		return false
	}
	for _, r := range s.Thinking {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validSession(s Session) bool {
	if !validID(s.ID) || (s.CreatorID != "" && !validID(s.CreatorID)) || s.CreatedAt.IsZero() || s.UpdatedAt.Before(s.CreatedAt) {
		return false
	}
	if s.Status == "deleted" {
		return s.Name == "" && s.Provider == "" && s.Model == "" && s.Thinking == "" && s.CWD == ""
	}
	return (s.Status == "active" || s.Status == "deleting") && validName(s.Name) &&
		validSelection(Selection{s.Provider, s.Model, s.Thinking}) && filepath.IsAbs(s.CWD) &&
		len(s.CWD) <= 4096 && utf8.ValidString(s.CWD) && !strings.ContainsRune(s.CWD, 0)
}

func (s *Service) read(ctx context.Context) (catalog, error) {
	raw, err := s.config.Store.GetState(ctx, CatalogKey)
	if err != nil {
		return catalog{}, err
	}
	if raw == nil {
		return catalog{Schema: 1, Sessions: []Session{}}, nil
	}
	if len(raw) > MaxCatalogBytes {
		return catalog{}, errors.New("sessions: catalog exceeds byte limit")
	}
	var c catalog
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&c); err != nil {
		return c, fmt.Errorf("sessions: invalid catalog: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return c, errors.New("sessions: trailing catalog data")
	}
	if c.Schema != 1 || len(c.Sessions) > MaxSessions {
		return c, errors.New("sessions: invalid catalog schema or size")
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, item := range c.Sessions {
		if !validSession(item) || ids[item.ID] {
			return c, errors.New("sessions: invalid catalog entry")
		}
		ids[item.ID] = true
		if item.Status != "deleted" {
			if names[item.Name] {
				return c, errors.New("sessions: duplicate catalog name")
			}
			names[item.Name] = true
		}
	}
	return c, nil
}

// encode renders c for the store. When c is over a limit, the entries deleted
// longest ago leave it for a state row of their own, written first: until the
// catalog follows, both places say deleted.
func (s *Service) encode(ctx context.Context, c catalog) (json.RawMessage, error) {
	var moved []Session
	for {
		// Background lives only in SQLite conversations.background_since.
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		if len(raw) <= MaxCatalogBytes && len(c.Sessions) <= MaxSessions {
			for _, item := range moved {
				row, err := json.Marshal(item)
				if err != nil {
					return nil, err
				}
				if err = s.config.Store.PutState(ctx, deletedKey+item.ID, row); err != nil {
					return nil, err
				}
			}
			return raw, nil
		}
		oldest := -1
		for i, item := range c.Sessions {
			if item.Status == "deleted" && (oldest < 0 || item.UpdatedAt.Before(c.Sessions[oldest].UpdatedAt)) {
				oldest = i
			}
		}
		if oldest < 0 {
			return nil, errors.New("sessions: catalog exceeds byte limit")
		}
		moved = append(moved, c.Sessions[oldest])
		c.Sessions = slices.Delete(slices.Clone(c.Sessions), oldest, oldest+1)
	}
}

// find returns the index of id in c. A deleted entry that left the catalog is
// appended to c, so that it answers like one still in it.
func (s *Service) find(ctx context.Context, c *catalog, id string) (int, error) {
	for i, item := range c.Sessions {
		if item.ID == id {
			return i, nil
		}
	}
	raw, err := s.config.Store.GetState(ctx, deletedKey+id)
	if err != nil {
		return -1, err
	}
	if raw == nil {
		return -1, ErrNotFound
	}
	var item Session
	if err = json.Unmarshal(raw, &item); err != nil || item.ID != id || item.Status != "deleted" || !validSession(item) {
		return -1, errors.New("sessions: invalid deleted entry")
	}
	c.Sessions = append(c.Sessions, item)
	return len(c.Sessions) - 1, nil
}

func uniqueName(c catalog, name, except string) error {
	for _, item := range c.Sessions {
		if item.Status != "deleted" && item.ID != except && item.Name == name {
			return ErrNameTaken
		}
	}
	return nil
}

func directory(path string) (string, error) {
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("sessions: cwd must be absolute")
	}
	if len(path) > 4096 || !utf8.ValidString(path) || strings.ContainsRune(path, 0) {
		return "", errors.New("sessions: invalid cwd")
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("sessions: cwd: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("sessions: cwd: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("sessions: cwd is not a directory")
	}
	return filepath.Clean(path), nil
}

func (s *Service) Create(ctx context.Context, options CreateOptions) (Session, error) {
	return s.create(ctx, options, nil)
}

// CreateResident creates the singleton Resident root, On at epoch 1, with its
// catalog entry and settings in one store transaction. A second Resident is
// refused with an error wrapping store.ErrInvalidState.
func (s *Service) CreateResident(ctx context.Context, options CreateOptions, settings store.ResidentSettings) (Session, error) {
	return s.create(ctx, options, &settings)
}

func (s *Service) create(ctx context.Context, options CreateOptions, resident *store.ResidentSettings) (Session, error) {
	if !validName(options.Name) {
		return Session{}, errors.New("sessions: nonempty name of at most 100 characters required")
	}
	if options.CreatorID != "" && !validID(options.CreatorID) {
		return Session{}, errors.New("sessions: invalid creator ID")
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	cwd, err := directory(options.CWD)
	if err != nil {
		return Session{}, err
	}
	selection, err := s.config.Resolve(ctx, Selection{options.Provider, options.Model, options.Thinking})
	if err != nil {
		return Session{}, err
	}
	if !validSelection(selection) {
		return Session{}, errors.New("sessions: resolver returned invalid selection")
	}
	if resident != nil && !residentProviders[selection.Provider] {
		return Session{}, fmt.Errorf("provider %q: %w", selection.Provider, ErrResident)
	}
	if resident != nil && options.Background {
		return Session{}, fmt.Errorf("background: %w", ErrResident)
	}
	id := options.ID
	if id == "" {
		var idBytes [16]byte
		if _, err = rand.Read(idBytes[:]); err != nil {
			return Session{}, err
		}
		id = hex.EncodeToString(idBytes[:])
	} else if !validID(id) {
		return Session{}, errors.New("sessions: invalid session ID")
	}
	var more map[string]json.RawMessage
	if options.States != nil {
		if more, err = options.States(id, selection); err != nil {
			return Session{}, err
		}
	}
	now := time.Now().UTC()
	item := Session{CreatorID: options.CreatorID, ID: id, Name: options.Name, Provider: selection.Provider,
		Model: selection.Model, Thinking: selection.Thinking, CWD: cwd, Status: "active", CreatedAt: now, UpdatedAt: now}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	existing := 0
	for _, old := range c.Sessions {
		if old.Status != "deleted" {
			existing++
		}
	}
	if existing >= MaxSessions {
		return Session{}, errors.New("sessions: catalog entry limit reached")
	}
	if err = uniqueName(c, item.Name, ""); err != nil {
		return Session{}, err
	}
	if _, err = s.find(ctx, &c, item.ID); err == nil {
		return Session{}, errors.New("sessions: session ID already exists")
	} else if !errors.Is(err, ErrNotFound) {
		return Session{}, err
	}
	c.Sessions = append(c.Sessions, item)
	raw, err := s.encode(ctx, c)
	if err != nil {
		return Session{}, err
	}
	if resident != nil {
		err = s.config.Store.CreateResidentWithState(ctx, item.ID, CatalogKey, raw, *resident)
	} else {
		err = s.config.Store.CreateConversationWithState(ctx, item.ID, CatalogKey, raw, options.Background, more)
	}
	if err != nil {
		return Session{}, err
	}
	item.Background = options.Background
	return item, nil
}

func (s *Service) Get(ctx context.Context, id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	i, err := s.find(ctx, &c, id)
	if err != nil {
		return Session{}, err
	}
	item := c.Sessions[i]
	if item.Status != "deleted" {
		bg, err := s.config.Store.ConversationBackground(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return Session{}, err
		}
		item.Background = bg
	}
	return item, nil
}

func (s *Service) List(ctx context.Context, includeDeleted bool) ([]Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	bgSet, err := s.config.Store.BackgroundConversations(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]Session, 0, len(c.Sessions))
	for _, item := range c.Sessions {
		if includeDeleted || item.Status != "deleted" {
			if item.Status != "deleted" {
				item.Background = bgSet[item.ID]
			}
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return items, nil
}

func (s *Service) RequireActive(ctx context.Context, id string) (Session, error) {
	item, err := s.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	switch item.Status {
	case "deleting":
		return Session{}, ErrDeleting
	case "deleted":
		return Session{}, ErrDeleted
	}
	return item, nil
}

func (s *Service) Rename(ctx context.Context, id, name string) (Session, error) {
	if !validName(name) {
		return Session{}, ErrInvalidName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	i, err := s.find(ctx, &c, id)
	if err != nil {
		return Session{}, err
	}
	if c.Sessions[i].Status == "deleted" {
		return Session{}, ErrDeleted
	}
	if c.Sessions[i].Status == "deleting" {
		return Session{}, ErrDeleting
	}
	if err = uniqueName(c, name, id); err != nil {
		return Session{}, err
	}
	if c.Sessions[i].Name != name {
		c.Sessions[i].Name, c.Sessions[i].UpdatedAt = name, time.Now().UTC()
		raw, err := s.encode(ctx, c)
		if err != nil {
			return Session{}, err
		}
		if err = s.config.Store.PutSessionState(ctx, id, CatalogKey, raw); err != nil {
			return Session{}, err
		}
	}
	item := c.Sessions[i]
	bg, err := s.config.Store.ConversationBackground(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Session{}, err
	}
	item.Background = bg
	return item, nil
}

// Delete first makes deletion durable, then releases the catalog lock for host
// cleanup. Failed cleanup/purge stays retryable and never resumes model work.
func (s *Service) Delete(ctx context.Context, id string) (Session, error) {
	item, err := s.beginDelete(ctx, id)
	if err != nil || item.Status == "deleted" {
		return item, err
	}
	if err = s.config.Cleanup(ctx, id); err != nil {
		return item, fmt.Errorf("sessions: cleanup: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	i, err := s.find(ctx, &c, id)
	if err != nil {
		return Session{}, err
	}
	if c.Sessions[i].Status == "deleted" {
		return c.Sessions[i], nil
	}
	item = Session{CreatorID: c.Sessions[i].CreatorID, ID: id, Status: "deleted", CreatedAt: c.Sessions[i].CreatedAt, UpdatedAt: time.Now().UTC()}
	c.Sessions[i] = item
	raw, err := s.encode(ctx, c)
	if err != nil {
		return Session{}, err
	}
	if err = s.config.Store.DeleteConversationWithState(ctx, id, CatalogKey, raw); err != nil {
		return Session{}, fmt.Errorf("sessions: purge: %w", err)
	}
	return item, nil
}

func (s *Service) beginDelete(ctx context.Context, id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	i, err := s.find(ctx, &c, id)
	if err != nil {
		return Session{}, err
	}
	item := c.Sessions[i]
	if item.Status != "active" {
		return item, nil
	}
	if resident, err := s.isResident(ctx, id); err != nil {
		return Session{}, err
	} else if resident {
		return Session{}, ErrResident
	}
	if s.config.BeforeDelete != nil {
		if err = s.config.BeforeDelete(ctx, id); err != nil {
			return Session{}, err
		}
	}
	item.Status, item.UpdatedAt = "deleting", time.Now().UTC()
	c.Sessions[i] = item
	raw, err := s.encode(ctx, c)
	if err != nil {
		return Session{}, err
	}
	if err = s.config.Store.PutState(ctx, CatalogKey, raw); err != nil {
		return Session{}, err
	}
	return item, nil
}

func (s *Service) isResident(ctx context.Context, id string) (bool, error) {
	_, err := s.config.Store.Resident(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
