package engine

import (
	"context"
	"encoding/json"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

type phaseOutcome int

const (
	phaseContinue phaseOutcome = iota
	phaseNext
	phaseRetry
	phaseDone
)

type turn struct {
	e                 *Engine
	ctx               context.Context
	id                string
	s                 *session
	inputKey          string
	next              func(context.Context, string, bool) (bool, error)
	config            Config
	resident          *residentTurn
	facts             routeFacts
	route             string
	run               string
	finished          bool
	steps             int
	textContinuations int
	countedGoal       string // the goal this run is counted as a turn of
	lastText          string
	runSystem         string
	notes             stepNotes
	// A provider context overflow is retried once per run after compaction;
	// overflowErr keeps it until a step built after it commits, so a Resident
	// steered off the retry's answer folds again and a failure reports it.
	overflowErr     error
	overflowRetried bool
	nativeRequested bool // the last response has native calls to allow
	failure         string
	toolStarted     time.Time
	toolDetail      string
}

type stepState struct {
	step          int
	history       []store.Message
	skillSnapshot skills.Catalog
	system        string
	baseSystem    string
	routingAccept map[string]json.RawMessage
	notice        contextmanager.Assembly
	pin           *memoryPin
	messages      []provider.Message
	seenGoal      *goalSeen
	goalID        string
	modelStarted  time.Time
	req           provider.Request
	result        provider.Result
	answered      bool
	continueGoal  bool
	finalNote     string
	stepLimit     bool
	assistant     store.Message
}
