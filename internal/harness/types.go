// Package harness provides scoped instructions, template references, and goals.
// Durable facts stay in the existing Git memory API; this package is not a facts store.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound = errors.New("harness: not found")
	ErrConflict = errors.New("harness: revision conflict")
)

type StateStore interface {
	GetState(context.Context, string) (json.RawMessage, error)
	PutState(context.Context, string, json.RawMessage) error
}

// SkillResolver checks a reference against the installed skill service. It must not install or execute it.
type SkillResolver interface {
	ValidateReference(context.Context, string) error
}

type Kind string

const (
	Prompt   Kind = "prompt"
	Subagent Kind = "subagent"
	Skill    Kind = "skill"
)

// Entry Model, Thinking, CWD, Memory and CacheRetention are agents.spawn defaults of a subagent entry,
// whose Content is the child's standing brief.
type Entry struct {
	ID             string    `json:"id"`
	Kind           Kind      `json:"kind"`
	Title          string    `json:"title"`
	Content        string    `json:"content,omitempty"`
	Path           string    `json:"path,omitempty"`
	SkillReference string    `json:"skillReference,omitempty"`
	Model          string    `json:"model,omitempty"`
	Thinking       string    `json:"thinking,omitempty"`
	CWD            string    `json:"cwd,omitempty"`
	Memory         string    `json:"memory,omitempty"`
	CacheRetention string    `json:"cacheRetention,omitempty"`
	Version        int       `json:"version"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type Goal struct {
	ID          string     `json:"id"`
	Objective   string     `json:"objective"`
	TokenBudget int64      `json:"tokenBudget"`
	TokensUsed  int64      `json:"tokensUsed"`
	Turns       int64      `json:"turns"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"createdAt"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
	CancelledAt *time.Time `json:"cancelledAt,omitempty"`
}
