package engine

import (
	"context"
	"time"

	"github.com/nickspopov/stead/internal/skills"
)

type turn struct {
	e           *Engine
	ctx         context.Context
	id          string
	s           *session
	config      Config
	run         string
	failure     string
	toolStarted time.Time
	toolDetail  string
}

type stepState struct {
	skillSnapshot skills.Catalog
	pin           *memoryPin
	seenGoal      *goalSeen
}
