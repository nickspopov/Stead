package engine

import (
	"context"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

type turn struct {
	e                 *Engine
	ctx               context.Context
	id                string
	s                 *session
	config            Config
	run               string
	textContinuations int
	// A provider context overflow is retried once per run after compaction;
	// overflowErr keeps it until a step built after it commits, so a Resident
	// steered off the retry's answer folds again and a failure reports it.
	overflowErr     error
	nativeRequested bool // the last response has native calls to allow
	failure         string
	toolStarted     time.Time
	toolDetail      string
}

type stepState struct {
	skillSnapshot skills.Catalog
	notice        contextmanager.Assembly
	pin           *memoryPin
	seenGoal      *goalSeen
	result        provider.Result
	assistant     store.Message
}
