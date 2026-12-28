// Package tasks owns durable work admission and scheduling, not conversation history.
package tasks

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/store"
	"github.com/robfig/cron/v3"
	_ "modernc.org/sqlite"
)

type Engine interface {
	StartConversation(context.Context) (string, error)
	Respond(context.Context, string, string) (string, error)
	Cancel(string) error
}

// RecoverableEngine exposes durable engine input receipts across the two databases.
// A true CompletedResponse means the final answer committed, even if its caller
// never received the result. Unknown inputs must never be reexecuted on recovery.
type RecoverableEngine interface {
	RespondInput(context.Context, string, string, string) (string, error)
	CompletedResponse(context.Context, string) (string, bool, error)
}

// NonblockingEngine atomically admits only an idle conversation. A false
// started with nil error means no input or model effect occurred; retry later.
type NonblockingEngine interface {
	TryRespondInput(context.Context, string, string, string) (answer string, started bool, err error)
}
type Delivery struct{ ID, JobID, ConversationID, Destination, Text, Error string }
type Config struct {
	Path               string
	Engine             Engine
	Workers            int
	MaxDepth           int
	MaxAgents          int
	MaxPendingMessages int
	MessageRateLimit   int
	PollInterval       time.Duration
	// CoordinationWorkers run only parent notices and work for conversations
	// with active children, in addition to Workers.
	CoordinationWorkers int
	// Deliver must honor cancellation. ID is a stable idempotency key: a crash can
	// leave delivery acknowledgement unknown and cause redelivery, never reexecution.
	Deliver      func(context.Context, Delivery) error
	Observe      func(context.Context, WatchSpec) (string, error)
	MisfireGrace time.Duration
	// ResolveDestination snapshots a stable destination for unsolicited parent replies.
	// Return empty, nil for internal/non-transport conversations.
	ResolveDestination func(context.Context, string) (string, error)
	// NotifyProgress is an optional UI/progress hook, called outside all locks.
	// It must enqueue or render only, never synchronously wait for a parent run.
	NotifyProgress func(ctx context.Context, parentID, childID, text string) error
	// RootPeers authenticates same-home roots through engine Store/catalog only.
	// It is called without a task transaction and must not reenter Tasks.
	RootPeers          func(context.Context, string, string) (bool, error)
	ListRootPeers      func(context.Context, string) ([]string, error)
	DeleteConversation func(context.Context, string) error
	// JobOccurred is an optional UI hook, called after a job occurrence is
	// admitted (or skipped) and after it finishes, outside all transactions.
	JobOccurred func(context.Context, Occurrence)
	// ChildStopped is an optional UI hook, called outside all transactions once
	// work of a cancelled child that was running has ended. Cancel does not
	// wait for the run, and no notice to the parent follows.
	ChildStopped func(parentID, childID string)
	// ResidentEpoch reports the epoch a conversation's work belongs to: 0 for
	// an ordinary conversation, the epoch of a Resident that is On, and an
	// error wrapping ErrFenced otherwise. A job occurrence passes its scheduled
	// time, other work 0; an occurrence scheduled before the Resident last
	// turned On is fenced. It reads the store only and is called inside task
	// transactions, so it must not call the task service.
	ResidentEpoch func(ctx context.Context, conversation string, scheduledNS int64) (int64, error)
}
type Agent struct {
	ID             string  `json:"id"`
	ParentID       string  `json:"parent_id"`
	Name           string  `json:"name"`
	Status         string  `json:"status"`
	Result         string  `json:"result"`
	Error          string  `json:"error"`
	Model          string  `json:"model"`
	Thinking       string  `json:"thinking"`
	Memory         string  `json:"memory"`
	Progress       string  `json:"progress"`
	Activity       string  `json:"activity"`
	ToolCount      int     `json:"tool_count"`
	LastTool       string  `json:"last_tool,omitempty"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	// WaitingOn lists what a waiting child waits on: its running commands and children.
	WaitingOn []string `json:"waiting_on,omitempty"`
	// FinishedNS is when the agent's newest work ended, zero when none did; only Collect fills it.
	FinishedNS int64 `json:"-"`
}

type AgentOptions struct {
	// ID is the child's conversation when the host recorded it before the
	// spawn; empty means a new one.
	ID               string `json:"-"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model"`
	Thinking         string `json:"thinking"`
	WorkingDirectory string `json:"working_directory,omitempty"`
	// Memory is "full" or "none"; empty means full.
	Memory string `json:"memory,omitempty"`
	// CacheRetention is the spawn-time prompt-cache retention (role or parent).
	CacheRetention string `json:"cache_retention,omitempty"`
	// NativeTools are tools the claude CLI runs itself for a claude-cli child.
	// The engine keeps them in a record of the conversation.
	NativeTools []string `json:"-"`
}

// SenderNamer resolves the name of a sending conversation, such as a root
// session's name. Without it the subagent name is used.
type SenderNamer interface {
	SenderName(context.Context, string) (string, error)
}

// LabelName collapses label delimiters so a name cannot forge a host label.
func LabelName(name string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool {
		return r == '[' || r == ']' || r == ':' || r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}), " ")
	if name == "" {
		name = "root"
	}
	return name
}

// Relationship is the sender's relation as seen by the recipient.
func Relationship(sender, recipient Agent) string {
	switch {
	case recipient.ParentID == sender.ID:
		return "parent"
	case sender.ParentID != "" && sender.ParentID == recipient.ID:
		return "child"
	case sender.ParentID != "" && sender.ParentID == recipient.ParentID:
		return "sibling"
	}
	return "peer"
}

func (s *Service) senderName(ctx context.Context, id string) (string, error) {
	if namer, ok := s.cfg.Engine.(SenderNamer); ok {
		return namer.SenderName(ctx, id)
	}
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM agents WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return LabelName(name), err
}

func parentOf(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var parent string
	err := tx.QueryRowContext(ctx, `SELECT parent_id FROM agents WHERE id=?`, id).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return parent, err
}

// CommandEngine reports whether a conversation still owns commands whose
// completion will wake it. A child's completion notice waits for them.
type CommandEngine interface {
	CommandsUnsettled(ctx context.Context, conversation string) (bool, error)
}

// agentStatus derives the status a waiting child shows: its last turn ended
// while its commands or children still ran, and its completion is deferred.
const agentStatus = `CASE WHEN status='completed' AND deferred_work<>'' THEN 'waiting' ELSE status END`

// AgentEngine resolves and validates per-conversation model settings before work admission.
type AgentEngine interface {
	StartAgentConversation(context.Context, string, AgentOptions) (string, AgentOptions, error)
	// DiscardAgentConversation removes a conversation it started whose child
	// was not admitted.
	DiscardAgentConversation(context.Context, string) error
}
type Admission struct {
	ID          string `json:"id"`
	SenderID    string `json:"sender_id"`
	RecipientID string `json:"recipient_id"`
	Status      string `json:"status"`
	Result      string `json:"result"`
	Error       string `json:"error"`
}
type JobSpec struct {
	Name, Prompt, ConversationID, Destination, Timezone string
	At                                                  time.Time
	Interval                                            time.Duration
	// Kind defaults to once or interval when omitted. Heartbeat continues an
	// existing conversation; watch observes state without model execution.
	Kind, Cron string
	// DeliveryMode defaults to steer for new heartbeats and follow_up otherwise.
	DeliveryMode string
	// Source is agent (default) or user; model APIs cannot create user schedules.
	Source string
	Watch  *WatchSpec
	// MissedPolicy defaults to run_once: coalesce, never burst replay.
	MissedPolicy string
	// OverlapPolicy only supports skip. DSTPolicy only supports cron_standard:
	// nonexistent local times are skipped; repeated local times occur twice.
	OverlapPolicy, DSTPolicy string
}
type Job struct {
	ID, Name, ConversationID, Destination, Timezone, MissedPolicy string
	Kind, Cron, OverlapPolicy, DSTPolicy                          string
	DeliveryMode                                                  string `json:"delivery_mode"`
	Source                                                        string `json:"source"`
	Watch                                                         *WatchSpec
	Next                                                          time.Time
	Interval                                                      time.Duration
	Enabled, Cancelled                                            bool
}
type Occurrence struct {
	ID, JobID, ConversationID, Status, Result, Error, DeliveryStatus, DeliveryError string
	ScheduledAt                                                                     time.Time
}

type Service struct {
	db        *sql.DB
	cfg       Config
	lock      *os.File
	mu        sync.Mutex
	life      sync.Mutex
	deleteMu  sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	active    map[string]execution
	closed    bool
	lastError error
	unsettled []unsettledTurn
	sweep     steeringSweep // scheduler ticks only
}

func Open(cfg Config) (*Service, error) {
	if cfg.Path == "" || cfg.Engine == nil {
		return nil, errors.New("tasks: Path and Engine are required")
	}
	if cfg.MaxPendingMessages == 0 {
		cfg.MaxPendingMessages = 64
	}
	if cfg.MessageRateLimit == 0 {
		cfg.MessageRateLimit = 30
	}
	if cfg.MaxPendingMessages < 1 || cfg.MessageRateLimit < 1 {
		return nil, errors.New("tasks: message queue and rate limits must be positive")
	}
	if cfg.MaxDepth == 0 {
		cfg.MaxDepth = 4
	}
	if cfg.MaxAgents == 0 {
		cfg.MaxAgents = 1000
	}
	if cfg.MaxDepth < 1 || cfg.MaxAgents < 1 {
		return nil, errors.New("tasks: MaxDepth and MaxAgents must be positive")
	}
	if cfg.Workers == 0 {
		cfg.Workers = 16
	}
	if cfg.Workers < 1 || cfg.Workers > 64 {
		return nil, errors.New("tasks: Workers must be 1..64")
	}
	if cfg.CoordinationWorkers == 0 {
		cfg.CoordinationWorkers = 1
	}
	if cfg.CoordinationWorkers < 1 || cfg.CoordinationWorkers > 16 {
		return nil, errors.New("tasks: CoordinationWorkers must be 1..16")
	}
	if cfg.MisfireGrace == 0 {
		cfg.MisfireGrace = time.Minute
	}
	if cfg.MisfireGrace < 0 {
		return nil, errors.New("tasks: negative MisfireGrace")
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.PollInterval < time.Millisecond {
		return nil, errors.New("tasks: PollInterval must be at least 1ms")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(cfg.Path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("tasks: another service owns this database: %w", err)
	}
	// Create/chmod before SQLite opens so WAL/SHM inherit private DB permissions.
	dbFile, err := os.OpenFile(cfg.Path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		lock.Close()
		return nil, err
	}
	err = errors.Join(dbFile.Chmod(0600), dbFile.Close())
	if err != nil {
		lock.Close()
		return nil, err
	}
	absPath, err := filepath.Abs(cfg.Path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: absPath}).String() + "?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Service{db: db, cfg: cfg, lock: lock, active: make(map[string]execution)}
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE IF NOT EXISTS agents (id TEXT PRIMARY KEY,parent_id TEXT NOT NULL,name TEXT NOT NULL,status TEXT NOT NULL,result TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',parent_destination TEXT NOT NULL DEFAULT '',UNIQUE(parent_id,name));
 CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY,name TEXT NOT NULL,prompt TEXT NOT NULL,conversation_id TEXT NOT NULL,destination TEXT NOT NULL,timezone TEXT NOT NULL,missed_policy TEXT NOT NULL,interval_ns INTEGER NOT NULL,next_ns INTEGER NOT NULL,enabled INTEGER NOT NULL,cancelled INTEGER NOT NULL DEFAULT 0,kind TEXT NOT NULL DEFAULT 'once',cron TEXT NOT NULL DEFAULT '',overlap_policy TEXT NOT NULL DEFAULT 'skip',dst_policy TEXT NOT NULL DEFAULT 'cron_standard',watch_spec TEXT NOT NULL DEFAULT '',watch_state TEXT NOT NULL DEFAULT '',watch_initialized INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS work (id TEXT PRIMARY KEY,sender_id TEXT NOT NULL DEFAULT '',conversation_id TEXT NOT NULL,dedup_key TEXT,job_id TEXT NOT NULL DEFAULT '',prompt TEXT NOT NULL,status TEXT NOT NULL,result TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',scheduled_ns INTEGER NOT NULL,created_ns INTEGER NOT NULL,destination TEXT NOT NULL DEFAULT '',delivery_status TEXT NOT NULL DEFAULT '',delivery_error TEXT NOT NULL DEFAULT '',delivery_text TEXT NOT NULL DEFAULT '',delivery_after_ns INTEGER NOT NULL DEFAULT 0,kind TEXT NOT NULL DEFAULT 'engine',watch_spec TEXT NOT NULL DEFAULT '',notified INTEGER NOT NULL DEFAULT 0,notify_parent INTEGER NOT NULL DEFAULT 0,UNIQUE(sender_id,conversation_id,dedup_key));
 CREATE INDEX IF NOT EXISTS work_pending ON work(status,created_ns);
 CREATE INDEX IF NOT EXISTS work_conversation ON work(conversation_id,created_ns);
 CREATE INDEX IF NOT EXISTS jobs_due ON jobs(enabled,next_ns);`)
	if err == nil {
		err = migrateSchema(db)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Start recovers unknown running executions visibly. It retries only input the
// engine never stored.
func (s *Service) Start(parent context.Context) error {
	s.life.Lock()
	defer s.life.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("tasks: service closed")
	}
	if s.cancel != nil {
		s.mu.Unlock()
		return errors.New("tasks: already started")
	}
	s.mu.Unlock()
	if err := parent.Err(); err != nil {
		return err
	}
	if err := s.reconcileSteering(parent, true); err != nil {
		return err
	}
	if err := s.recoverExecutions(parent); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(parent, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// An interrupted turn of a waiting child is its terminal notice: the wait ends.
	if _, err = tx.ExecContext(parent, `UPDATE work SET notify_parent=2,notified=0 WHERE status IN ('running','receipt_unknown') AND conversation_id IN (SELECT id FROM agents WHERE deferred_work<>'')`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(parent, `UPDATE agents SET deferred_work='' WHERE deferred_work<>'' AND EXISTS (SELECT 1 FROM work WHERE conversation_id=agents.id AND status IN ('running','receipt_unknown'))`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(parent, `UPDATE work SET finished_ns=?,status='interrupted',error='execution interrupted; effects may have occurred',delivery_status=CASE WHEN destination<>'' AND kind<>'watch' THEN 'pending' ELSE '' END WHERE status IN ('running','receipt_unknown')`, time.Now().UnixNano()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(parent, `UPDATE work SET finished_ns=?,status='cancelled',error='cancelled execution interrupted; effects may have occurred' WHERE status='cancelling'`, time.Now().UnixNano()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(parent, `UPDATE agents SET status='interrupted',error='execution interrupted; effects may have occurred' WHERE status='running'`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(parent, `UPDATE work SET delivery_status='pending' WHERE delivery_status='delivering'`); err != nil {
		return err
	}
	// A Resident heartbeat still queued from an earlier process never runs; one
	// already absorbed has left pending in reconcileSteering above.
	if err = s.expireHeartbeats(parent, tx, math.MaxInt64); err != nil {
		return err
	}
	if err = settleIdle(parent, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.cancel = cancel
	s.done = make(chan struct{})
	s.unsettled = nil // settled above from the receipts
	s.sweep = steeringSweep{}
	s.mu.Unlock()
	var wg sync.WaitGroup
	launch := func(f func(context.Context)) { wg.Add(1); go func() { defer wg.Done(); f(ctx) }() }
	launch(s.scheduler)
	if s.cfg.Deliver != nil {
		launch(s.deliveries)
	}
	for i := 0; i < s.cfg.Workers; i++ {
		launch(func(ctx context.Context) { s.worker(ctx, false) })
	}
	for i := 0; i < s.cfg.CoordinationWorkers; i++ {
		launch(func(ctx context.Context) { s.worker(ctx, true) })
	}
	go func() { wg.Wait(); close(s.done) }()
	return nil
}

func (s *Service) Stop(ctx context.Context) error {
	s.life.Lock()
	defer s.life.Unlock()
	return s.stop(ctx)
}
func (s *Service) stop(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		s.mu.Lock()
		if s.done == done {
			s.cancel = nil
		}
		s.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) Close() error {
	s.life.Lock()
	defer s.life.Unlock()
	if err := s.stop(context.Background()); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	err := s.db.Close()
	return errors.Join(err, s.lock.Close())
}
func id() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func (s *Service) Spawn(ctx context.Context, parentID, name, prompt string) (Agent, error) {
	return s.SpawnWithOptions(ctx, parentID, name, prompt, AgentOptions{})
}

func (s *Service) SpawnWithOptions(ctx context.Context, parentID, name, prompt string, options AgentOptions) (Agent, error) {
	if parentID == "" || name == "" || prompt == "" {
		return Agent{}, errors.New("tasks: parent, name and prompt required")
	}
	var exists string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM agents WHERE parent_id=? AND name=?`, parentID, name).Scan(&exists)
	if err == nil {
		return Agent{}, errors.New("tasks: child name already exists")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Agent{}, err
	}
	destination, err := s.notificationDestination(ctx, parentID)
	if err != nil {
		return Agent{}, err
	}
	// Refuse before a conversation exists; the check that decides is the one
	// in the transaction below.
	if err = s.checkSpawn(ctx, s.db, parentID); err != nil {
		return Agent{}, err
	}
	parentEpoch, err := s.epoch(ctx, parentID, 0)
	if err != nil {
		return Agent{}, err
	}
	parentName, err := s.senderName(ctx, parentID)
	if err != nil {
		return Agent{}, err
	}
	source := store.Source{Kind: "agent", ID: parentID, Name: parentName, Relation: "parent", OriginRequestID: RunOrigin(ctx, parentID)}
	var conv string
	if engine, ok := s.cfg.Engine.(AgentEngine); ok {
		conv, options, err = engine.StartAgentConversation(ctx, parentID, options)
	} else if options.ID != "" || options.Provider != "" || options.Model != "" || options.Thinking != "" || options.WorkingDirectory != "" || options.Memory != "" || len(options.NativeTools) > 0 {
		return Agent{}, errors.New("tasks: engine does not support agent model selection")
	} else {
		conv, err = s.cfg.Engine.StartConversation(ctx)
	}
	if err != nil {
		return Agent{}, err
	}
	model := options.Model
	if options.Provider != "" {
		model = options.Provider + "/" + options.Model
	}
	// Deferred before the rollback, so it runs once the transaction is over.
	admitted := false
	defer func() {
		if !admitted {
			s.discardUnadmitted(ctx, conv)
		}
	}()
	a := Agent{ID: conv, ParentID: parentID, Name: name, Status: "pending", Model: model, Thinking: options.Thinking, Memory: options.Memory}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Agent{}, err
	}
	defer tx.Rollback()
	if err = s.checkSpawn(ctx, tx, parentID); err != nil {
		return Agent{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO agents(id,parent_id,name,status,parent_destination,model,thinking,memory,parent_epoch) VALUES(?,?,?,'pending',?,?,?,?,?)`, conv, parentID, name, destination, model, options.Thinking, options.Memory, parentEpoch); err != nil {
		return Agent{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work(id,sender_id,conversation_id,prompt,status,scheduled_ns,created_ns,notify_parent,source) VALUES(?,?,?,?,'pending',?,?,1,?)`, id(), parentID, conv, prompt, time.Now().UnixNano(), time.Now().UnixNano(), encodeSource(source)); err != nil {
		return Agent{}, err
	}
	if err = tx.Commit(); err != nil {
		return Agent{}, err
	}
	admitted = true
	return a, nil
}

// checkSpawn refuses a new child of parentID beyond the limits or under a
// cancelled parent.
func (s *Service) checkSpawn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, parentID string) error {
	var depth, count, parentCancelled int
	if err := q.QueryRowContext(ctx, `WITH RECURSIVE ancestors(id,parent_id) AS (SELECT id,parent_id FROM agents WHERE id=? UNION ALL SELECT a.id,a.parent_id FROM agents a JOIN ancestors p ON a.id=p.parent_id) SELECT COUNT(*) FROM ancestors`, parentID).Scan(&depth); err != nil {
		return err
	}
	if depth >= s.cfg.MaxDepth {
		return errors.New("tasks: maximum subagent depth reached")
	}
	// Only agents with unfinished work count. Their own status can be behind it:
	// a stop leaves it active, and settling an earlier input ends it early.
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE status NOT IN ('cancelled','deleted') AND (deferred_work<>'' OR id IN (SELECT conversation_id FROM work WHERE status IN ('pending','running','cancelling','receipt_unknown','awaiting_response')))`).Scan(&count); err != nil {
		return err
	}
	if count >= s.cfg.MaxAgents {
		return errors.New("tasks: maximum agent count reached")
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id=? AND status IN ('cancelled','deleted')`, parentID).Scan(&parentCancelled); err != nil {
		return err
	}
	if parentCancelled != 0 {
		return errors.New("tasks: parent cancelled")
	}
	return nil
}

// discardUnadmitted removes the conversation of a spawn that failed. A failed
// commit can still have admitted the child, and until then anyone could write
// to the conversation, so it stays unless neither a child nor work exists.
func (s *Service) discardUnadmitted(ctx context.Context, conversation string) {
	ctx = context.WithoutCancel(ctx)
	var used bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE id=?) OR EXISTS(SELECT 1 FROM work WHERE conversation_id=?)`, conversation, conversation).Scan(&used)
	if engine, ok := s.cfg.Engine.(AgentEngine); ok && err == nil && !used {
		err = engine.DiscardAgentConversation(ctx, conversation)
	}
	if err != nil {
		s.report(fmt.Errorf("tasks: conversation %s of a refused subagent remains: %w", conversation, err))
	}
}

func (s *Service) Send(ctx context.Context, senderID, recipientID, dedupKey, text string) (Admission, error) {
	if len(text) > 16*1024 {
		return Admission{}, errors.New("tasks: message exceeds 16KiB")
	}
	if senderID == "" || recipientID == "" || dedupKey == "" || text == "" {
		return Admission{}, errors.New("tasks: sender, recipient, dedup key and text required")
	}
	rootPeer, err := s.rootPeers(ctx, senderID, recipientID)
	if err != nil {
		return Admission{}, err
	}
	// A child messaging its parent reports where its completion would: the
	// destination of its latest assignment (spawn or parent message).
	var destination string
	senderEpoch := int64(-1)
	err = s.db.QueryRowContext(ctx, `SELECT parent_destination,parent_epoch FROM agents WHERE id=? AND parent_id=?`, senderID, recipientID).Scan(&destination, &senderEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		destination, err = s.destination(ctx, recipientID)
	}
	if err != nil {
		return Admission{}, err
	}
	epoch, fenceErr := s.epoch(ctx, recipientID, 0)
	if fenceErr == nil && senderEpoch >= 0 && senderEpoch != epoch {
		fenceErr = fmt.Errorf("child of epoch %d, parent at %d: %w", senderEpoch, epoch, ErrFenced)
	}
	if fenceErr != nil && !errors.Is(fenceErr, ErrFenced) {
		return Admission{}, fenceErr
	}
	senderName, err := s.senderName(ctx, senderID)
	if err != nil {
		return Admission{}, err
	}
	// A parent's message assigns new work: the child's next completion goes
	// where the sending run answers, as at spawn.
	var toChild int
	var childEpoch int64
	err = s.db.QueryRowContext(ctx, `SELECT 1,parent_epoch FROM agents WHERE id=? AND parent_id=?`, recipientID, senderID).Scan(&toChild, &childEpoch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Admission{}, err
	}
	var assignment string
	if toChild != 0 {
		if assignment, err = s.notificationDestination(ctx, senderID); err != nil {
			return Admission{}, err
		}
		// A child of an earlier epoch reports to nobody; new work for it
		// would run with its answer dropped.
		current, epochErr := s.epoch(ctx, senderID, 0)
		switch {
		case epochErr != nil && !errors.Is(epochErr, ErrFenced):
			return Admission{}, epochErr
		case fenceErr != nil:
		case epochErr != nil:
			fenceErr = epochErr
		case current != childEpoch:
			fenceErr = fmt.Errorf("tasks: child belongs to an earlier epoch of its parent (%d, now %d) and cannot take new work; spawn a new child: %w", childEpoch, current, ErrFenced)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Admission{}, err
	}
	defer tx.Rollback()
	var related int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE (id=? AND parent_id=?) OR (id=? AND parent_id=?) OR (id=? AND parent_id<>'' AND parent_id=(SELECT parent_id FROM agents WHERE id=?) AND id<>?)`, senderID, recipientID, recipientID, senderID, senderID, recipientID, recipientID).Scan(&related); err != nil {
		return Admission{}, err
	}
	if related == 0 && !rootPeer {
		return Admission{}, errors.New("tasks: messages require a parent, child, sibling or authorized same-home root relationship")
	}
	a := Admission{SenderID: senderID, RecipientID: recipientID}
	err = tx.QueryRowContext(ctx, `SELECT id,status,result,error FROM work WHERE sender_id=? AND conversation_id=? AND dedup_key=?`, senderID, recipientID, dedupKey).Scan(&a.ID, &a.Status, &a.Result, &a.Error)
	if err == nil {
		var prior string
		if err = tx.QueryRowContext(ctx, `SELECT prompt FROM work WHERE id=?`, a.ID).Scan(&prior); err != nil {
			return Admission{}, err
		}
		if prior != text {
			return Admission{}, errors.New("tasks: dedup key reused with different text")
		}
		return a, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Admission{}, err
	}
	if fenceErr != nil {
		return Admission{}, fenceErr
	}
	var pending, recent int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work WHERE conversation_id=? AND kind='a2a' AND status IN ('pending','running','cancelling','receipt_unknown','awaiting_response')`, recipientID).Scan(&pending); err != nil {
		return Admission{}, err
	}
	if pending >= s.cfg.MaxPendingMessages {
		return Admission{}, ErrMessageQueueFull
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work WHERE sender_id=? AND conversation_id=? AND kind='a2a' AND created_ns>=?`, senderID, recipientID, time.Now().Add(-messageRateWindow).UnixNano()).Scan(&recent); err != nil {
		return Admission{}, err
	}
	if recent >= s.cfg.MessageRateLimit {
		return Admission{}, ErrMessageRateLimited
	}
	var status string
	_ = tx.QueryRowContext(ctx, `SELECT status FROM agents WHERE id IN (?,?) AND status IN ('cancelled','deleted') LIMIT 1`, recipientID, senderID).Scan(&status)
	if status == "cancelled" || status == "deleted" {
		return Admission{}, errors.New("tasks: sender or recipient cancelled")
	}
	var recipientName string
	if err = tx.QueryRowContext(ctx, `SELECT name FROM agents WHERE id=?`, recipientID).Scan(&recipientName); err == nil {
		failures, countErr := providerFailures(ctx, tx, recipientID)
		if countErr != nil {
			return Admission{}, countErr
		}
		if failures >= providerFailureLimit {
			var upward int
			if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id=? AND parent_id=?`, senderID, recipientID).Scan(&upward); err != nil {
				return Admission{}, err
			}
			if upward != 0 {
				return Admission{}, fmt.Errorf("tasks: parent %s: its provider failed %d times in a row recently; wait or ask the owner", recipientName, failures)
			}
			return Admission{}, fmt.Errorf("tasks: child %s failed on its provider %d times in a row; do not resend: spawn a replacement child with another model (agents.spawn model=...) or ask the owner", recipientName, failures)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Admission{}, err
	}
	if toChild != 0 {
		// A child has one return destination. Retargeting it while earlier work
		// (or its descendants') is unfinished or unreported would reroute that
		// earlier result, so a send from another destination waits for it.
		var current string
		var unfinished int
		if err = tx.QueryRowContext(ctx, `SELECT parent_destination,
			(SELECT COUNT(*) FROM work WHERE conversation_id=agents.id AND (status IN ('pending','running','cancelling','receipt_unknown','awaiting_response') OR (notify_parent<>0 AND notified=0)))
			+ (SELECT COUNT(*) FROM agents c WHERE c.parent_id=agents.id AND (c.status IN ('pending','running') OR c.deferred_work<>''))
			+ (deferred_work<>'')
			FROM agents WHERE id=?`, recipientID).Scan(&current, &unfinished); err != nil {
			return Admission{}, err
		}
		if current != assignment && unfinished > 0 {
			return Admission{}, fmt.Errorf("tasks: child %s still has unfinished work whose result goes elsewhere (local vs Slack); wait for its result or spawn another child", recipientName)
		}
	}
	sender, recipient := Agent{ID: senderID}, Agent{ID: recipientID}
	if sender.ParentID, err = parentOf(ctx, tx, senderID); err != nil {
		return Admission{}, err
	}
	if recipient.ParentID, err = parentOf(ctx, tx, recipientID); err != nil {
		return Admission{}, err
	}
	source := store.Source{Kind: "agent", ID: senderID, Name: senderName, Relation: Relationship(sender, recipient), OriginRequestID: RunOrigin(ctx, senderID)}
	a.ID = id()
	a.Status = "pending"
	// A parent's message continues its child: the child's final answer returns to
	// the parent as a completion notice. Upward and sibling messages do not echo.
	notifyParent := recipient.ParentID == senderID
	if _, err = tx.ExecContext(ctx, `INSERT INTO work(id,sender_id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns,destination,delivery_mode,kind,notify_parent,source,epoch) VALUES(?,?,?,?,?,'pending',?,?,?,'steer','a2a',?,?,?)`, a.ID, senderID, recipientID, dedupKey, text, time.Now().UnixNano(), time.Now().UnixNano(), destination, notifyParent, encodeSource(source), epoch); err != nil {
		return Admission{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status<>'running'`, recipientID); err != nil {
		return Admission{}, err
	}
	if toChild != 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE agents SET parent_destination=? WHERE id=? AND parent_id=?`, assignment, recipientID, senderID); err != nil {
			return Admission{}, err
		}
	}
	return a, tx.Commit()
}

func (s *Service) Collect(ctx context.Context, parentID string) ([]Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,parent_id,name,`+agentStatus+`,result,error,model,thinking,memory,progress,
 COALESCE((SELECT MAX(finished_ns) FROM work WHERE conversation_id=agents.id),0) FROM agents WHERE parent_id=? ORDER BY name`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		var a Agent
		if err = rows.Scan(&a.ID, &a.ParentID, &a.Name, &a.Status, &a.Result, &a.Error, &a.Model, &a.Thinking, &a.Memory, &a.Progress, &a.FinishedNS); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (s *Service) Admission(ctx context.Context, admissionID string) (Admission, error) {
	var a Admission
	err := s.db.QueryRowContext(ctx, `SELECT id,sender_id,conversation_id,status,result,error FROM work WHERE id=?`, admissionID).Scan(&a.ID, &a.SenderID, &a.RecipientID, &a.Status, &a.Result, &a.Error)
	return a, err
}

// Cancel stops a direct child and its descendants, including pending admissions.
func (s *Service) Cancel(ctx context.Context, parentID, childID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owned int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id=? AND parent_id=?`, childID, parentID).Scan(&owned); err != nil {
		return err
	}
	if owned == 0 {
		return errors.New("tasks: child not owned by parent")
	}
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE descendants(id) AS (SELECT id FROM agents WHERE id=? UNION ALL SELECT a.id FROM agents a JOIN descendants d ON a.parent_id=d.id) SELECT id FROM descendants`, childID)
	if err != nil {
		return err
	}
	children := []string{}
	for rows.Next() {
		var child string
		if err = rows.Scan(&child); err != nil {
			rows.Close()
			return err
		}
		children = append(children, child)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, child := range children {
		if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='cancelled',error='cancelled by parent',deferred_work='' WHERE id=? AND status<>'deleted'`, child); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work SET status=CASE WHEN status='running' THEN 'cancelling' ELSE 'cancelled' END,error='cancelled by parent',finished_ns=CASE WHEN status='running' THEN finished_ns ELSE ? END WHERE conversation_id=? AND status IN ('pending','running','receipt_unknown','awaiting_response')`, time.Now().UnixNano(), child); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET enabled=0,cancelled=1 WHERE conversation_id=?`, child); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	var cancelErr error
	for _, child := range children {
		s.cancelActive(child)
		cancelErr = errors.Join(cancelErr, s.cfg.Engine.Cancel(child))
	}
	return cancelErr
}

// Notifications from nested children inherit the root transport destination.
func (s *Service) notificationDestination(ctx context.Context, conv string) (string, error) {
	var destination string
	err := s.db.QueryRowContext(ctx, `SELECT parent_destination FROM agents WHERE id=?`, conv).Scan(&destination)
	if err == nil {
		return destination, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return s.destination(ctx, conv)
}
func (s *Service) destination(ctx context.Context, conv string) (string, error) {
	if d, ok := RunDestination(ctx, conv); ok {
		return d, nil
	}
	if s.cfg.ResolveDestination != nil {
		return s.cfg.ResolveDestination(ctx, conv)
	}
	// Without a transport resolver, root conversation IDs are stable destinations;
	// internal subagent conversations do not have an external destination.
	var internal int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id=?`, conv).Scan(&internal); err != nil {
		return "", err
	}
	if internal > 0 {
		return "", nil
	}
	return conv, nil
}
func (s *Service) cancelActive(key string) {
	s.mu.Lock()
	for workID, run := range s.active {
		if workID == key || run.conv == key {
			run.cancel()
		}
	}
	s.mu.Unlock()
}

func normalizeSpec(spec JobSpec) (JobSpec, error) {
	if spec.Name == "" || spec.Timezone == "" {
		return spec, errors.New("tasks: name and timezone required")
	}
	loc, err := time.LoadLocation(spec.Timezone)
	if err != nil {
		return spec, err
	}
	if spec.Kind == "" {
		spec.Kind = "once"
		if spec.Interval > 0 {
			spec.Kind = "interval"
		}
	}
	if spec.MissedPolicy == "" {
		spec.MissedPolicy = "run_once"
	}
	if spec.MissedPolicy != "skip" && spec.MissedPolicy != "run_once" {
		return spec, errors.New("tasks: MissedPolicy must be skip or run_once")
	}
	if spec.OverlapPolicy == "" {
		spec.OverlapPolicy = "skip"
	}
	if spec.OverlapPolicy != "skip" {
		return spec, errors.New("tasks: OverlapPolicy must be skip")
	}
	if spec.DSTPolicy == "" {
		spec.DSTPolicy = "cron_standard"
	}
	if spec.DSTPolicy != "cron_standard" {
		return spec, errors.New("tasks: DSTPolicy must be cron_standard")
	}
	switch spec.Kind {
	case "once":
		if spec.At.IsZero() || spec.Interval != 0 || spec.Cron != "" {
			return spec, errors.New("tasks: once requires At and no interval/cron")
		}
	case "interval", "heartbeat", "watch":
		if spec.Kind == "heartbeat" && spec.Interval == 0 {
			spec.Interval = 5 * time.Minute
		}
		if spec.Interval < time.Millisecond || spec.Cron != "" {
			return spec, errors.New("tasks: recurring jobs require interval >=1ms and no cron")
		}
		if spec.At.IsZero() {
			spec.At = time.Now().Add(spec.Interval)
		}
	case "cron":
		if spec.Interval != 0 {
			return spec, errors.New("tasks: cron cannot have interval")
		}
		schedule, err := parseCron(spec.Cron, spec.Timezone)
		if err != nil {
			return spec, err
		}
		if spec.At.IsZero() {
			spec.At = schedule.Next(time.Now().In(loc))
		}
	default:
		return spec, errors.New("tasks: invalid job kind")
	}
	if spec.At.IsZero() {
		return spec, errors.New("tasks: schedule has no future occurrence")
	}
	if spec.Source == "" {
		spec.Source = "agent"
	}
	if spec.Source != "agent" && spec.Source != "user" {
		return spec, errors.New("tasks: source must be agent or user")
	}
	if spec.DeliveryMode == "" {
		spec.DeliveryMode = "follow_up"
		if spec.Kind == "heartbeat" {
			spec.DeliveryMode = "steer"
		}
	}
	if spec.DeliveryMode != "follow_up" && spec.DeliveryMode != "steer" {
		return spec, errors.New("tasks: delivery mode must be steer or follow_up")
	}
	if spec.DeliveryMode == "steer" && spec.Kind != "heartbeat" {
		return spec, errors.New("tasks: steer delivery requires heartbeat")
	}
	if spec.Kind == "heartbeat" && spec.ConversationID == "" {
		return spec, errors.New("tasks: heartbeat requires an existing conversation")
	}
	if spec.Kind == "watch" {
		if spec.Watch == nil {
			return spec, errors.New("tasks: Watch required")
		}
		if err := validateWatch(*spec.Watch); err != nil {
			return spec, err
		}
	} else if spec.Prompt == "" {
		return spec, errors.New("tasks: prompt required")
	}
	return spec, nil
}
func parseCron(expr, zone string) (cron.Schedule, error) {
	if strings.Contains(expr, "TZ=") || strings.HasPrefix(expr, "@") {
		return nil, errors.New("tasks: cron requires five fields; timezone is separate")
	}
	return cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse("CRON_TZ=" + zone + " " + expr)
}
func jobFromSpec(jobID string, s JobSpec) Job {
	return Job{ID: jobID, Name: s.Name, ConversationID: s.ConversationID, Destination: s.Destination, Timezone: s.Timezone, MissedPolicy: s.MissedPolicy, Next: s.At, Interval: s.Interval, Enabled: true, Kind: s.Kind, Cron: s.Cron, OverlapPolicy: s.OverlapPolicy, DSTPolicy: s.DSTPolicy, Watch: s.Watch, DeliveryMode: s.DeliveryMode, Source: s.Source}
}
func (s *Service) Schedule(ctx context.Context, spec JobSpec) (Job, error) {
	spec, err := normalizeSpec(spec)
	if err != nil {
		return Job{}, err
	}
	if spec.ConversationID == "" && spec.Kind != "watch" {
		spec.ConversationID, err = s.cfg.Engine.StartConversation(ctx)
		if err != nil {
			return Job{}, err
		}
	}
	j := jobFromSpec(id(), spec)
	watch := ""
	if spec.Watch != nil {
		b, _ := json.Marshal(spec.Watch)
		watch = string(b)
	}
	return j, insertJob(ctx, s.db, j, spec.Prompt, watch)
}

func insertJob(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, j Job, prompt, watch string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO jobs(id,name,prompt,conversation_id,destination,timezone,missed_policy,interval_ns,next_ns,enabled,kind,cron,overlap_policy,dst_policy,watch_spec,delivery_mode,source) VALUES(?,?,?,?,?,?,?,?,?,1,?,?,?,?,?,?,?)`, j.ID, j.Name, prompt, j.ConversationID, j.Destination, j.Timezone, j.MissedPolicy, int64(j.Interval), j.Next.UnixNano(), j.Kind, j.Cron, j.OverlapPolicy, j.DSTPolicy, watch, j.DeliveryMode, j.Source)
	return err
}

// UpdateJob edits future occurrences only; in-flight work keeps its admitted snapshot.
func (s *Service) UpdateJob(ctx context.Context, jobID string, spec JobSpec) (Job, error) {
	var conv, destination, source string
	var cancelled, enabled bool
	if err := s.db.QueryRowContext(ctx, `SELECT conversation_id,destination,cancelled,enabled,source FROM jobs WHERE id=?`, jobID).Scan(&conv, &destination, &cancelled, &enabled, &source); err != nil {
		return Job{}, err
	}
	if cancelled {
		return Job{}, errors.New("tasks: job cancelled")
	}
	if spec.Source != "" && spec.Source != source {
		return Job{}, errors.New("tasks: cannot change schedule source")
	}
	spec.Source = source
	if spec.ConversationID == "" {
		spec.ConversationID = conv
	}
	spec, err := normalizeSpec(spec)
	if err != nil {
		return Job{}, err
	}
	if spec.Destination == "" {
		spec.Destination = destination
	}
	j := jobFromSpec(jobID, spec)
	j.Enabled = enabled
	watch := ""
	if spec.Watch != nil {
		b, _ := json.Marshal(spec.Watch)
		watch = string(b)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE jobs SET name=?,prompt=?,conversation_id=?,destination=?,timezone=?,missed_policy=?,interval_ns=?,next_ns=?,kind=?,cron=?,overlap_policy=?,dst_policy=?,watch_state=CASE WHEN watch_spec=? THEN watch_state ELSE '' END,watch_initialized=CASE WHEN watch_spec=? THEN watch_initialized ELSE 0 END,watch_spec=?,delivery_mode=? WHERE id=? AND cancelled=0`, j.Name, spec.Prompt, j.ConversationID, j.Destination, j.Timezone, j.MissedPolicy, int64(j.Interval), j.Next.UnixNano(), j.Kind, j.Cron, j.OverlapPolicy, j.DSTPolicy, watch, watch, watch, j.DeliveryMode, j.ID)
	return j, err
}
func (s *Service) Jobs(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,conversation_id,destination,timezone,missed_policy,next_ns,interval_ns,enabled,cancelled,kind,cron,overlap_policy,dst_policy,watch_spec,delivery_mode,source FROM jobs ORDER BY next_ns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		var j Job
		var next int64
		var watch string
		if err = rows.Scan(&j.ID, &j.Name, &j.ConversationID, &j.Destination, &j.Timezone, &j.MissedPolicy, &next, &j.Interval, &j.Enabled, &j.Cancelled, &j.Kind, &j.Cron, &j.OverlapPolicy, &j.DSTPolicy, &watch, &j.DeliveryMode, &j.Source); err != nil {
			return nil, err
		}
		loc, _ := time.LoadLocation(j.Timezone)
		j.Next = time.Unix(0, next).In(loc)
		if watch != "" {
			j.Watch = &WatchSpec{}
			if err = json.Unmarshal([]byte(watch), j.Watch); err != nil {
				return nil, err
			}
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FailedJobs returns the position of the newest failed job occurrence by
// conversation; an empty conversation means all, one without failures is
// absent. Each failure gets the next position of its conversation in the
// transaction that records it; those before positions existed have none.
func (s *Service) FailedJobs(ctx context.Context, conversation string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,MAX(failed_seq) FROM work WHERE failed_seq>0 AND (?1='' OR conversation_id=?1) GROUP BY conversation_id`, conversation)
	if err != nil {
		return nil, fmt.Errorf("tasks failed jobs: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var seq int64
		if err = rows.Scan(&id, &seq); err != nil {
			return nil, fmt.Errorf("tasks failed jobs: %w", err)
		}
		out[id] = seq
	}
	return out, rows.Err()
}

func (s *Service) Occurrences(ctx context.Context, jobID string) ([]Occurrence, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,job_id,conversation_id,status,result,error,delivery_status,delivery_error,scheduled_ns FROM work WHERE job_id=? ORDER BY created_ns`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Occurrence{}
	for rows.Next() {
		var o Occurrence
		var at int64
		if err = rows.Scan(&o.ID, &o.JobID, &o.ConversationID, &o.Status, &o.Result, &o.Error, &o.DeliveryStatus, &o.DeliveryError, &at); err != nil {
			return nil, err
		}
		o.ScheduledAt = time.Unix(0, at)
		out = append(out, o)
	}
	return out, rows.Err()
}
func (s *Service) PauseJob(ctx context.Context, jobID string) error {
	return s.setJobEnabled(ctx, jobID, false)
}
func (s *Service) ResumeJob(ctx context.Context, jobID string) error {
	return s.setJobEnabled(ctx, jobID, true)
}
func (s *Service) setJobEnabled(ctx context.Context, jobID string, enabled bool) error {
	r, err := s.db.ExecContext(ctx, `UPDATE jobs SET enabled=? WHERE id=? AND cancelled=0`, enabled, jobID)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return errors.New("tasks: unknown or cancelled job")
	}
	return nil
}

// CancelJob cancels the schedule and queued occurrences, not an active occurrence.
func (s *Service) CancelJob(ctx context.Context, jobID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `UPDATE jobs SET enabled=0,cancelled=1 WHERE id=?`, jobID)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return errors.New("tasks: unknown job")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work SET finished_ns=?,status='cancelled',error='schedule cancelled before execution' WHERE job_id=? AND status='pending'`, time.Now().UnixNano(), jobID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) CancelOccurrence(ctx context.Context, occurrenceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var conv, status string
	if err = tx.QueryRowContext(ctx, `SELECT conversation_id,status FROM work WHERE id=? AND job_id<>''`, occurrenceID).Scan(&conv, &status); err != nil {
		return err
	}
	if status != "pending" && status != "running" && status != "receipt_unknown" && status != "awaiting_response" {
		return errors.New("tasks: occurrence is not active")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work SET finished_ns=CASE WHEN status='running' THEN finished_ns ELSE ? END,status=CASE WHEN status='running' THEN 'cancelling' ELSE 'cancelled' END,error='occurrence cancelled' WHERE id=?`, time.Now().UnixNano(), occurrenceID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.cancelActive(occurrenceID)
	// Per-occurrence context cancellation cannot accidentally cancel another
	// unrelated admission that happens to share the engine conversation.
	return nil
}
