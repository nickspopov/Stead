// Package host is the daemon's small typed owner facade over the existing
// runtime. Local clients reach it through the local API; Slack keeps its own
// in-process transport ledger. It owns no execution state of its own: inputs
// are task work rows, runs are engine runs, and command receipts are small
// state.sqlite records keyed by the client request ID.
package host

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

var (
	ErrInvalid  = errors.New("host: invalid request")
	ErrNotFound = errors.New("host: not found")
	ErrReadOnly = errors.New("host: conversation is read-only for local clients")
	// ErrSignIn: the model's provider has no usable sign-in; also an ErrInvalid.
	ErrSignIn      = errors.New("host: sign-in needed")
	ErrUnsupported = errors.New("host: operation unsupported for this conversation")
	ErrConflict    = errors.New("host: request conflicts with existing state")
	ErrStaleRun    = errors.New("host: expected run is not the active run")
	// ErrInvalidReplyTo: reply_to names no agent message the input may reply
	// to: a Chat final or message of the Resident, an agent prose message of
	// an ordinary conversation.
	ErrInvalidReplyTo = fmt.Errorf("%w: reply_to must name a final or resident.reply message in this Resident's Chat, or an agent message (m:<id>) of this ordinary conversation", ErrInvalid)
	// ErrUnknown means admission may have committed: resolve or retry the same request ID.
	ErrUnknown = errors.New("host: admission outcome unknown; retry with the same request_id")
	// ErrChanging: the stores kept changing during every observation; nothing was done, retry.
	ErrChanging = errors.New("host: state changing; retry")
	// ErrTransportDisabled keeps a Slack delivery pending until Slack is enabled.
	ErrTransportDisabled = errors.New("host: Slack transport disabled")
)

const (
	OriginLocal = "local"
	OriginSlack = "slack"
	OriginChild = "child"

	ModeFollowUp = "follow_up"
	ModeSteer    = "steer"

	CommandCreate = "conversation.create"
	CommandInput  = "input.submit"
	CommandStop   = "conversation.stop"
	CommandModel  = "model.set"
	// CommandNativeTools sets the claude CLI tools of a conversation.
	CommandNativeTools = "native_tools.set"
	// CommandChannel admits a message from an external program as non-owner work.
	CommandChannel = "channel.deliver"

	// Trust levels of a channel sender.
	TrustPeer     = "peer"
	TrustExternal = "external"

	ReceiptAccepted = "accepted"
	ReceiptSettled  = "settled"
	// ReceiptPending: the request is bound but its admission outcome is not
	// yet known; retry the same request ID. ReceiptRejected: nothing was
	// admitted (Detail says why); the same request ID may be retried.
	ReceiptPending  = "pending"
	ReceiptRejected = "rejected"

	// EventSnapshotInvalidate tells subscribers to refetch Sections.
	EventSnapshotInvalidate = engine.EventSnapshotInvalidate

	// MaxInputBytes reuses the chat CLI's 1 MiB line bound.
	MaxInputBytes        = 1 << 20
	maxRequestID         = 128
	MaxVoiceContextRunes = 1000
)

// StopScope is Engine.Cancel's actual effect on one conversation. Children,
// schedules and persistent shells are not stopped.
var StopScope = []string{"active_run", "queued_work", "goal", "non_persistent_shells"}

// StopSubagents is added to a subtree stop's scope when it cancelled working subagents.
const StopSubagents = "subagents"

// StaleRunError details a rejected stop; it matches ErrStaleRun.
type StaleRunError struct{ ExpectedRunID, CurrentRunID, CurrentStatus string }

func (e *StaleRunError) Error() string {
	return fmt.Sprintf("host: expected run %s, current run %s is %s", e.ExpectedRunID, e.CurrentRunID, e.CurrentStatus)
}
func (e *StaleRunError) Is(target error) bool { return target == ErrStaleRun }

// Host is built once by the daemon composition. Slack* callbacks are set only
// when the Slack transport runs in this process.
type Host struct {
	Home        string
	ArtifactDir string
	Engine      *engine.Engine
	Store       *store.Store
	Tasks       *tasks.Service
	Processes   *processes.Service
	Memory      *memory.Memory

	SlackDeliver func(ctx context.Context, conversation, text, dedupKey string) error
	SlackFile    func(ctx context.Context, conversation, path, title string) error
	// SlackStop returns ErrTransportDisabled when no Slack service is attached.
	SlackStop func(conversation string) error
	SlackCall func(ctx context.Context, conversation, method string, args json.RawMessage, write bool) (json.RawMessage, error)

	mu      sync.Mutex
	slackMu sync.Mutex
	slackDB *sql.DB
	fileMu  sync.Mutex
}

// Receipt is the durable admission/settlement record of one owner command.
// WorkStatus is read live from tasks for input.submit.
type Receipt struct {
	RequestID      string    `json:"request_id"`
	CommandID      string    `json:"command_id"`
	Type           string    `json:"type"`
	ConversationID string    `json:"conversation_id"`
	Status         string    `json:"status"`
	Duplicate      bool      `json:"duplicate,omitempty"`
	WorkID         string    `json:"work_id,omitempty"`
	WorkStatus     string    `json:"work_status,omitempty"`
	Mode           string    `json:"mode,omitempty"`
	RunID          string    `json:"run_id,omitempty"`
	Scope          []string  `json:"scope,omitempty"`
	Detail         string    `json:"detail,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	// Digest binds a request ID to one normalized command; Name is the
	// resolved name of a create, used to adopt it after an interrupted commit.
	Digest string `json:"digest"`
	Name   string `json:"name,omitempty"`
}

func (h *Host) Close() error {
	h.slackMu.Lock()
	defer h.slackMu.Unlock()
	if h.slackDB == nil {
		return nil
	}
	err := h.slackDB.Close()
	h.slackDB = nil
	return err
}

// ---- origin and destination ----

// Origin is child (task agent) > slack (Slack route or pending Slack /new
// anchor in slack.sqlite) > local. Roots of either origin are writable locally.
func (h *Host) Origin(ctx context.Context, conversation string) (string, error) {
	if _, _, err := h.Store.LatestRun(ctx, conversation); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("%w: conversation", ErrNotFound)
		}
		return "", err
	}
	return h.origin(ctx, conversation)
}

func (h *Host) origin(ctx context.Context, conversation string) (string, error) {
	if h.Tasks != nil {
		_, child, err := h.Tasks.Parent(ctx, conversation)
		if err != nil {
			return "", err
		}
		if child {
			return OriginChild, nil
		}
	}
	routed, err := h.slackRouted(ctx, conversation)
	if err != nil {
		return "", err
	}
	if routed {
		return OriginSlack, nil
	}
	return OriginLocal, nil
}

// SlackThread is engine.Engine.SlackThread: a Slack-routed root by stored
// routing (a canonical thread or a pending /new anchor), the routing Deliver
// follows. Transport state is not consulted: a final queued now may be
// delivered after the transport returns.
func (h *Host) SlackThread(ctx context.Context, conversation string) (bool, error) {
	origin, err := h.origin(ctx, conversation)
	return origin == OriginSlack, err
}

// ResolveDestination is tasks.Config.ResolveDestination: Slack roots keep their
// conversation ID as transport destination; local roots and children have none,
// so their results stay in history and the work row.
func (h *Host) ResolveDestination(ctx context.Context, conversation string) (string, error) {
	origin, err := h.origin(ctx, conversation)
	if err != nil || origin != OriginSlack {
		return "", err
	}
	return conversation, nil
}

// Deliver is tasks.Config.Deliver. Only Slack-routed targets reach Slack, even
// for destinations snapshotted before this resolver existed.
func (h *Host) Deliver(ctx context.Context, d tasks.Delivery) error {
	target := d.Destination
	if target == "" {
		target = d.ConversationID
	}
	routed, err := h.slackRouted(ctx, target)
	if err != nil {
		return err
	}
	if !routed {
		return nil
	}
	if h.SlackDeliver == nil {
		return ErrTransportDisabled
	}
	text := d.Text
	if d.Error != "" {
		text = "Background task failed: " + d.Error
	}
	return h.SlackDeliver(ctx, target, text, d.ID)
}

// slackRouted reads slack.sqlite read-only, also when the transport is off.
func (h *Host) slackRouted(ctx context.Context, conversation string) (bool, error) {
	// A Resident one-shot may have a pending anchor, but that thread is
	// never the conversation's default delivery destination.
	if h.Store != nil {
		if resident, err := h.Store.IsResident(ctx, conversation); err != nil || resident {
			return false, err
		}
	}
	db, err := h.slackLedger()
	if err != nil || db == nil {
		return false, err
	}
	// A ledger not yet opened by a Slack service with reply-only routes has no reply_only column; all its routes are canonical.
	var replyOnly bool
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('routes') WHERE name='reply_only'`).Scan(&replyOnly); err != nil {
		return false, err
	}
	canonical := ""
	if replyOnly {
		canonical = " AND reply_only=0"
	}
	var routed bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM routes WHERE conversation=?`+canonical+`) OR EXISTS(SELECT 1 FROM outbox WHERE new_conversation=?)`, conversation, conversation).Scan(&routed)
	return routed, err
}

func (h *Host) slackLedger() (*sql.DB, error) {
	h.slackMu.Lock()
	defer h.slackMu.Unlock()
	if h.slackDB != nil {
		return h.slackDB, nil
	}
	path := filepath.Join(h.Home, "slack.sqlite")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	uri := &url.URL{Scheme: "file", Path: path}
	uri.RawQuery = url.Values{"mode": {"ro"}, "_pragma": {"query_only(1)", "busy_timeout(5000)"}}.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	h.slackDB = db
	return db, nil
}

// ---- command receipts ----

func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestID {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}

func requestKey(id string) string { return "host/v1/request/" + id }

func digest(parts ...string) string {
	sum := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(sum, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (h *Host) readReceipt(ctx context.Context, requestID string) (*Receipt, error) {
	raw, err := h.Store.GetState(ctx, requestKey(requestID))
	if err != nil || raw == nil {
		return nil, err
	}
	var r Receipt
	if err = json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("host: invalid receipt %s: %w", requestID, err)
	}
	return &r, nil
}

func (h *Host) writeReceipt(ctx context.Context, r Receipt) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return h.Store.PutState(ctx, requestKey(r.RequestID), raw)
}

// prior returns an existing receipt for the same command, or ErrConflict when
// the request ID was used for a different one.
func (h *Host) prior(ctx context.Context, requestID, kind, sum string) (*Receipt, error) {
	if !validRequestID(requestID) {
		return nil, fmt.Errorf("%w: request_id must be 1-%d characters of [A-Za-z0-9._:-]", ErrInvalid, maxRequestID)
	}
	r, err := h.readReceipt(ctx, requestID)
	if err != nil || r == nil {
		return nil, err
	}
	if r.Type != kind || r.Digest != sum {
		return nil, fmt.Errorf("%w: request_id already used for a different command", ErrConflict)
	}
	return r, nil
}

// Receipt resolves a lost acknowledgement. A pending receipt is resolved
// against the durable target (task work by dedup key, session by allocated
// ID); one still pending means the outcome is unknown: retry the same ID.
func (h *Host) Receipt(ctx context.Context, requestID string) (Receipt, error) {
	if !validRequestID(requestID) {
		return Receipt{}, fmt.Errorf("%w: request_id", ErrInvalid)
	}
	r, err := h.readReceipt(ctx, requestID)
	if err != nil {
		return Receipt{}, err
	}
	if r == nil {
		return Receipt{}, fmt.Errorf("%w: no receipt for request", ErrNotFound)
	}
	// A rejected receipt is resolved too: a later retry may have admitted work.
	if r.Status == ReceiptPending || r.Status == ReceiptRejected {
		resolved, err := h.resolvePending(ctx, *r)
		if err != nil {
			return *r, err
		}
		r = &resolved
	}
	return h.live(ctx, *r)
}

func (h *Host) resolvePending(ctx context.Context, r Receipt) (Receipt, error) {
	switch r.Type {
	case CommandInput, CommandChannel:
		a, ok, err := h.Tasks.AdmissionByKey(ctx, r.ConversationID, workKey(r))
		if err != nil || !ok {
			return r, err
		}
		return h.accept(ctx, r, a), nil
	case CommandCreate, CommandResidentCreate:
		if _, err := h.Engine.Sessions.Get(ctx, r.ConversationID); errors.Is(err, sessions.ErrNotFound) {
			return r, nil
		} else if err != nil {
			return r, err
		}
		return h.settleCreate(ctx, r), nil
	}
	return r, nil
}

func (h *Host) live(ctx context.Context, r Receipt) (Receipt, error) {
	if r.WorkID != "" && h.Tasks != nil {
		a, err := h.Tasks.Admission(ctx, r.WorkID)
		if err != nil {
			return r, err
		}
		r.WorkStatus = a.Status
		if a.Error != "" {
			r.Detail = a.Error
		}
	}
	return r, nil
}

// requireRoot admits a local-client write to a root conversation, local or
// Slack-routed, and returns its origin; subagent conversations are read-only here.
func (h *Host) requireRoot(ctx context.Context, conversation string) (string, error) {
	origin, err := h.Origin(ctx, conversation)
	if err != nil {
		return "", err
	}
	if origin == OriginChild {
		return "", fmt.Errorf("%w: origin %s", ErrReadOnly, origin)
	}
	if err = h.Engine.RequireSessionAdmission(ctx, conversation); err != nil {
		if errors.Is(err, sessions.ErrDeleted) || errors.Is(err, sessions.ErrDeleting) {
			return "", fmt.Errorf("%w: %v", ErrNotFound, err)
		}
		return "", err
	}
	return origin, nil
}

// reject records a definitive failure: nothing was admitted. The same request
// ID may be retried.
func (h *Host) reject(ctx context.Context, r Receipt, cause error) error {
	r.Status, r.Detail = ReceiptRejected, cause.Error()
	return errors.Join(cause, h.writeReceipt(ctx, r))
}

// signInError is an invalid request whose text is only the owner's next step.
type signInError string

func (e signInError) Error() string        { return string(e) }
func (e signInError) Is(target error) bool { return target == ErrInvalid || target == ErrSignIn }

// invalidModel is the ErrInvalid of a refused model selection. A missing
// sign-in reads as the sentence it is, without error prefixes.
func invalidModel(err error) error {
	if message := provider.SignInMessage(err); message != "" {
		return signInError(message)
	}
	return fmt.Errorf("%w: %v", ErrInvalid, err)
}

func (h *Host) emit(conversation string, sections ...string) {
	if h.Engine.Observer != nil {
		h.Engine.Observer.Observe(engine.Event{Kind: EventSnapshotInvalidate, ConversationID: conversation, Sections: sections, At: time.Now().UTC()})
	}
}

// ---- commands ----

// QueueCounts reports pending work rows (all modes, and steer only).
func (h *Host) QueueCounts(ctx context.Context, conversation string) (pending, steerPending int, err error) {
	return h.Tasks.QueueCounts(ctx, conversation)
}

type CreateRequest struct {
	RequestID, Name, CWD, Provider, Model, Thinking string
	Background                                      bool
	// NativeTools is the list the conversation is created with, so that its
	// first run already has it (see SetNativeTool).
	NativeTools []string
}

// CreateLocalConversation creates an owner-created managed root (no CreatorID)
// through the session catalog. The root's ID is allocated and recorded in a
// pending receipt before the catalog commit, so a retry after an interrupted
// create finds exactly that root and never creates a second one.
func (h *Host) CreateLocalConversation(ctx context.Context, req CreateRequest) (Receipt, error) {
	if h.Engine.Sessions == nil {
		return Receipt{}, errors.New("host: session catalog unavailable")
	}
	sum := createDigest(req)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandCreate, sum)
	if err != nil {
		return Receipt{}, err
	}
	durable := context.WithoutCancel(ctx)
	if r != nil && (r.Status == ReceiptPending || r.Status == ReceiptRejected) {
		if _, err = h.Engine.Sessions.Get(durable, r.ConversationID); err == nil {
			return h.settleCreate(durable, *r), nil
		} else if !errors.Is(err, sessions.ErrNotFound) {
			return Receipt{}, err
		}
	} else if r != nil {
		r.Duplicate = true
		return *r, nil
	} else {
		name := req.Name
		if name == "" {
			name = "Local " + time.Now().Format("2006-01-02 15:04:05")
		}
		r = &Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandCreate, ConversationID: newID(), Digest: sum, Name: name, CreatedAt: time.Now().UTC()}
	}
	// Every create attempt, first or retry, is preceded by a durable pending
	// receipt holding the allocated ID.
	r.Status, r.Detail = ReceiptPending, ""
	if err = h.writeReceipt(durable, *r); err != nil {
		return Receipt{}, err
	}
	cwd := req.CWD
	if cwd == "" {
		if cwd, err = os.UserHomeDir(); err != nil {
			return Receipt{}, err
		}
	}
	options := sessions.CreateOptions{ID: r.ConversationID, Name: r.Name, CWD: cwd, Provider: req.Provider, Model: req.Model, Thinking: req.Thinking, Background: req.Background}
	if len(req.NativeTools) > 0 {
		options.States = func(id string, s sessions.Selection) (map[string]json.RawMessage, error) {
			return engine.NativeToolsState(id, s.Provider, s.Model, req.NativeTools)
		}
	}
	_, err = h.Engine.Sessions.Create(durable, options)
	if err != nil {
		// Whether the catalog committed is decided only by reading it back.
		if _, getErr := h.Engine.Sessions.Get(durable, r.ConversationID); getErr == nil {
			return h.settleCreate(durable, *r), nil
		} else if !errors.Is(getErr, sessions.ErrNotFound) {
			return *r, fmt.Errorf("%w: %v", ErrUnknown, errors.Join(err, getErr))
		}
		if errors.Is(err, sessions.ErrNameTaken) {
			err = fmt.Errorf("%w: %v", ErrConflict, err)
		} else if errors.Is(err, engine.ErrNativeTools) {
			err = fmt.Errorf("%w: %v", ErrInvalid, err)
		} else {
			err = invalidModel(err)
		}
		return Receipt{}, h.reject(durable, *r, err)
	}
	return h.settleCreate(durable, *r), nil
}

func createDigest(req CreateRequest) string {
	fields := []string{CommandCreate, req.Name, req.CWD, req.Provider, req.Model, req.Thinking}
	if req.Background {
		fields = append(fields, "background")
	}
	if len(req.NativeTools) > 0 {
		fields = append(append(fields, "native_tools"), req.NativeTools...)
	}
	return digest(fields...)
}

// settleCreate publishes the outcome. A failed receipt write leaves the
// pending receipt, which still resolves to this root by its ID.
func (h *Host) settleCreate(ctx context.Context, r Receipt) Receipt {
	r.Status, r.Detail = ReceiptSettled, ""
	_ = h.writeReceipt(ctx, r)
	if r.Type == CommandResidentCreate {
		h.Engine.ObserveResidentChanged(ctx, r.ConversationID)
	}
	h.emit(r.ConversationID, "conversations", "snapshot")
	return r
}

type InputRequest struct {
	RequestID, ConversationID, Text, Mode string
	// AttachmentIDs are staged owner images (StageAttachment), follow_up only.
	AttachmentIDs []string
	// Voice marks Text as the owner's recognized speech (Source.Via voice);
	// VoiceContext is the earlier voice dialogue the model sees as context.
	Voice        bool
	VoiceContext string
	// ResidentEpoch, when set, admits the input only while ConversationID is
	// the Resident On at this epoch.
	ResidentEpoch int64
	// ReplyTo is the key of the agent message the input replies to
	// (store.Source.ReplyTo): a Chat key f:/a: in the Resident, m:<message
	// id> of agent prose in an ordinary conversation; not with Voice.
	ReplyTo string
	// Goal makes Text the goal of the conversation. GoalReplaces is the
	// unfinished goal it takes the place of; without it such a goal refuses
	// the input (engine.ErrGoalActive).
	Goal         bool
	GoalReplaces string
}

func inputKey(requestID string) string { return "local:" + requestID }

// workKey is the task dedup key of a command's work. A channel request ID is
// derived from the channel and message ID, so it is the key itself.
func workKey(r Receipt) string {
	if r.Type == CommandChannel {
		return r.RequestID
	}
	return inputKey(r.RequestID)
}

// SendInput durably admits owner text as task work on the daemon's workers.
// steer is absorbed by an active run at its next tool-safe boundary,
// otherwise it runs as the next turn, like follow_up. In a Slack-routed root
// steer is admitted as follow_up and the turn's answer stays local: owner
// input via local has no transport destination (tasks).
func (h *Host) SendInput(ctx context.Context, req InputRequest) (Receipt, error) {
	if req.Mode == "" {
		req.Mode = ModeFollowUp
	}
	if req.Mode != ModeFollowUp && req.Mode != ModeSteer {
		return Receipt{}, fmt.Errorf("%w: mode must be follow_up or steer", ErrInvalid)
	}
	if (strings.TrimSpace(req.Text) == "" && len(req.AttachmentIDs) == 0) || len(req.Text) > MaxInputBytes || !utf8.ValidString(req.Text) {
		return Receipt{}, fmt.Errorf("%w: text must be UTF-8 up to %d bytes and nonempty without attachments", ErrInvalid, MaxInputBytes)
	}
	if len(req.AttachmentIDs) > MaxInputAttachments {
		return Receipt{}, fmt.Errorf("%w: at most %d attachments per input", ErrInvalid, MaxInputAttachments)
	}
	// Checked before the digest, whose attachment tail could otherwise spell
	// a reply_to pair (no attachment ID has a colon).
	for _, id := range req.AttachmentIDs {
		if !validAttachmentID(id) {
			return Receipt{}, fmt.Errorf("%w: attachment %q", ErrInvalid, id)
		}
	}
	// A steered row is appended inside the task transaction, where the
	// attachment binding cannot be resolved; images always start a turn.
	if len(req.AttachmentIDs) > 0 && req.Mode != ModeFollowUp {
		return Receipt{}, fmt.Errorf("%w: inputs with attachments run as the next turn; use mode follow_up", ErrInvalid)
	}
	parts := append([]string{CommandInput, req.ConversationID, req.Mode, req.Text}, req.AttachmentIDs...)
	source := store.Source{Kind: "owner", Via: "local", RequestID: req.RequestID}
	if req.Voice {
		if req.Mode != ModeFollowUp {
			return Receipt{}, fmt.Errorf("%w: voice input runs as the next turn; use mode follow_up", ErrInvalid)
		}
		if !utf8.ValidString(req.VoiceContext) || utf8.RuneCountInString(req.VoiceContext) > MaxVoiceContextRunes {
			return Receipt{}, fmt.Errorf("%w: voice context must be UTF-8 of at most %d characters", ErrInvalid, MaxVoiceContextRunes)
		}
		parts = append(parts, "voice", req.VoiceContext)
		source.Via, source.VoiceContext = "voice", req.VoiceContext
	}
	if req.ResidentEpoch != 0 {
		parts = append(parts, "epoch", strconv.FormatInt(req.ResidentEpoch, 10))
	}
	if req.ReplyTo != "" {
		if req.Voice {
			return Receipt{}, fmt.Errorf("%w: voice input carries no reply_to", ErrInvalidReplyTo)
		}
		_, err := h.Engine.Store.InputReplyTarget(ctx, req.ConversationID, req.ReplyTo)
		if errors.Is(err, store.ErrNotFound) {
			return Receipt{}, ErrInvalidReplyTo
		}
		if err != nil {
			return Receipt{}, err
		}
		parts = append(parts, "reply_to", req.ReplyTo)
		source.ReplyTo = req.ReplyTo
	}
	if req.Goal {
		if req.Voice {
			return Receipt{}, fmt.Errorf("%w: voice input sets no goal", ErrInvalid)
		}
		parts = append(parts, "goal:"+req.GoalReplaces)
		source.Goal, source.GoalReplaces = true, req.GoalReplaces
	} else if req.GoalReplaces != "" {
		return Receipt{}, fmt.Errorf("%w: only a goal replaces a goal", ErrInvalid)
	}
	r := Receipt{RequestID: req.RequestID, Type: CommandInput, ConversationID: req.ConversationID, Mode: req.Mode, Digest: digest(parts...)}
	return h.admit(ctx, r, req.Text, req.AttachmentIDs, source, req.ResidentEpoch)
}

// ChannelRequest is a message an external program delivers over a named
// channel. It is not owner input: the turn opens with a [channel ...] label.
// RequestID is localapi.ChannelRequestID(Channel, ID), so one channel message
// is admitted at most once per agent.
type ChannelRequest struct {
	RequestID, ConversationID, Channel, ID, Sender, Trust, Text string
}

// SendChannel admits a channel message as follow_up work. A repeat of the
// same channel message returns the first receipt, also with another body or
// another target conversation.
func (h *Host) SendChannel(ctx context.Context, req ChannelRequest) (Receipt, error) {
	if req.Trust != TrustPeer && req.Trust != TrustExternal {
		return Receipt{}, fmt.Errorf("%w: trust must be %s or %s", ErrInvalid, TrustPeer, TrustExternal)
	}
	if strings.TrimSpace(req.Text) == "" || len(req.Text) > MaxInputBytes || !utf8.ValidString(req.Text) || !utf8.ValidString(req.Sender) {
		return Receipt{}, fmt.Errorf("%w: text must be nonempty UTF-8 up to %d bytes", ErrInvalid, MaxInputBytes)
	}
	sender := engine.ChannelSender(req.Sender)
	r := Receipt{RequestID: req.RequestID, Type: CommandChannel, ConversationID: req.ConversationID, Mode: ModeFollowUp,
		Digest: digest(CommandChannel, req.Channel, req.ID)}
	source := store.Source{Kind: "channel", Via: req.Channel, ID: req.ID, Name: sender, Relation: req.Trust, RequestID: req.RequestID}
	return h.admit(ctx, r, engine.ChannelMessage(req.Channel, sender, req.Trust, req.Text), nil, source, 0)
}

// admit binds the request ID to the command in a pending receipt before the
// task row is written; admission and receipt commits ignore caller
// cancellation, so a disconnect never leaves work without a resolvable
// receipt, and a retry never admits twice. A nonzero residentEpoch admits
// only while the conversation is the Resident On at that epoch.
func (h *Host) admit(ctx context.Context, first Receipt, text string, attachments []string, source store.Source, residentEpoch int64) (Receipt, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, first.RequestID, first.Type, first.Digest)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil && r.Status != ReceiptPending && r.Status != ReceiptRejected {
		r.Duplicate = true
		return h.live(ctx, *r)
	}
	durable := context.WithoutCancel(ctx)
	key := workKey(first)
	if r != nil {
		// An earlier attempt may have committed the task row, in the
		// conversation it recorded; never admit twice.
		if a, ok, err := h.Tasks.AdmissionByKey(durable, r.ConversationID, key); err != nil {
			return *r, fmt.Errorf("%w: %v", ErrUnknown, err)
		} else if ok {
			recovered := h.accept(durable, *r, a)
			recovered.Duplicate = true
			return h.live(durable, recovered)
		}
		r.ConversationID = first.ConversationID
	}
	origin, err := h.requireRoot(ctx, first.ConversationID)
	if err == nil && source.Kind == "owner" && source.Via == "voice" && origin != OriginLocal {
		err = fmt.Errorf("%w: voice input needs a local root conversation", ErrUnsupported)
	}
	if err == nil && source.Kind == "owner" && source.Via == "voice" && residentEpoch == 0 {
		var resident bool
		if resident, err = h.Engine.Store.IsResident(ctx, first.ConversationID); err == nil && resident {
			err = fmt.Errorf("%w: voice input to the Resident must name the epoch of its call", engine.ErrResidentOff)
		}
	}
	if err == nil && residentEpoch != 0 {
		if epoch, epochErr := h.Engine.ResidentEpoch(ctx, first.ConversationID); epochErr != nil || epoch != residentEpoch {
			err = engine.ErrResidentOff
		}
	}
	// Before the attachments are bound to this request, which a refused goal
	// leaves for the next one; held until the message is admitted.
	if err == nil && source.Goal {
		var release func()
		if release, err = h.Engine.ReserveGoal(durable, first.ConversationID, text, source.GoalReplaces); err == nil {
			defer release()
		}
	}
	if err != nil {
		if r != nil {
			return Receipt{}, h.reject(durable, *r, err)
		}
		return Receipt{}, err
	}
	// A steer would be absorbed by whatever run is active, a Slack turn
	// included, and answered there; local input to a Slack root queues.
	if origin == OriginSlack {
		first.Mode = ModeFollowUp
	}
	if len(attachments) > 0 {
		if err = h.bindAttachments(durable, first.ConversationID, first.RequestID, attachments); err != nil {
			if r != nil {
				return Receipt{}, h.reject(durable, *r, err)
			}
			return Receipt{}, err
		}
	}
	if r == nil {
		first.CreatedAt = time.Now().UTC()
		r = &first
	}
	// Every enqueue attempt, first or retry, is preceded by a durable pending
	// receipt, so a lost final write still resolves to the task row.
	r.Status, r.Detail = ReceiptPending, ""
	if err = h.writeReceipt(durable, *r); err != nil {
		return Receipt{}, err
	}
	a, err := h.Tasks.EnqueueWithMode(input.WithResidentEpoch(durable, residentEpoch), r.ConversationID, key, text, first.Mode, source)
	if err != nil {
		// Whether the task row committed is decided only by reading it back.
		found, ok, lookupErr := h.Tasks.AdmissionByKey(durable, r.ConversationID, key)
		if lookupErr != nil {
			return *r, fmt.Errorf("%w: %v", ErrUnknown, errors.Join(err, lookupErr))
		}
		if !ok {
			return Receipt{}, h.reject(durable, *r, err)
		}
		a = found
	}
	return h.live(durable, h.accept(durable, *r, a))
}

// accept publishes an admitted input. A failed receipt write leaves the
// pending receipt, which still resolves to the same task row by dedup key.
func (h *Host) accept(ctx context.Context, r Receipt, a tasks.Admission) Receipt {
	r.Status, r.Detail, r.WorkID, r.CommandID = ReceiptAccepted, "", a.ID, a.ID
	_ = h.writeReceipt(ctx, r)
	h.emit(r.ConversationID, "snapshot")
	return r
}

type StopRequest struct {
	RequestID, ConversationID, ExpectedRunID string
	// Subtree stops the conversation and its subagents (Engine.StopSubtree);
	// on a settled subtree it changes nothing and the receipt has no scope.
	Subtree bool
}

// Stop is a conversation stop with Engine.Cancel semantics (StopScope), not a
// run-only cancel. A nonempty ExpectedRunID that is not the active run is
// rejected with a StaleRunError and no side effects; the check, the admission
// fence and the run cancellation are one engine critical section, so a
// successor run is never cancelled. Slack conversations stop through the Slack
// transport (its ledger records the cancellation) conversation-wide: there an
// ExpectedRunID is refused with ErrUnsupported because Slack cannot fence it.
func (h *Host) Stop(ctx context.Context, req StopRequest) (Receipt, error) {
	sum := digest(CommandStop, req.ConversationID, req.ExpectedRunID)
	if req.Subtree {
		sum = digest(CommandStop, req.ConversationID, req.ExpectedRunID, "subtree")
	}
	h.mu.Lock()
	r, err := h.prior(ctx, req.RequestID, CommandStop, sum)
	h.mu.Unlock()
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	origin, err := h.Origin(ctx, req.ConversationID)
	if err != nil {
		return Receipt{}, err
	}
	switch {
	case origin == OriginChild:
		return Receipt{}, fmt.Errorf("%w: stop a subagent through its parent", ErrUnsupported)
	case origin == OriginSlack && h.SlackStop != nil && req.ExpectedRunID != "":
		// Slack's own stop cancels whichever Slack turn is active; it cannot be
		// fenced to a run, so a run expectation is refused rather than implied.
		return Receipt{}, fmt.Errorf("%w: Slack conversations stop conversation-wide; omit expected_run_id", ErrUnsupported)
	case req.Subtree && req.ExpectedRunID != "":
		return Receipt{}, fmt.Errorf("%w: a subtree stop takes no expected_run_id", ErrInvalid)
	}
	settlement, err := h.Settlement(ctx, req.ConversationID)
	// An inconclusive observation must not decide a subtree stop: a settled
	// task would be recorded as stopped. Retry; then give up with no effect.
	for attempt := 1; err == nil && req.Subtree && slices.Equal(settlement.Reasons, []string{"changing"}); attempt++ {
		if attempt == changingAttempts {
			return Receipt{}, ErrChanging
		}
		time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		settlement, err = h.Settlement(ctx, req.ConversationID)
	}
	if err != nil {
		return Receipt{}, err
	}
	// An Off Resident is read-only: no stop record and no receipt. While
	// Stopping the explicit stop stays allowed.
	release, err := h.Engine.AdmitHostStop(ctx, req.ConversationID)
	if err != nil {
		return Receipt{}, err
	}
	defer release()
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandStop, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	// Only a stop of unfinished work is recorded: a follower of that work then
	// ends "stopped", and a finished task stays finished. The record is
	// written before the first effect and keeps the subtree unsettled until applied.
	working := len(settlement.Reasons) > 0
	if req.Subtree && !working {
		return receipt, h.saveStop(ctx, receipt) // nothing to stop: no scope, no effect
	}
	var previous *stopRecord
	record := stopRecord{At: receipt.CreatedAt, Instance: instance}
	if working {
		if previous, err = h.readStop(ctx, req.ConversationID); err != nil {
			return Receipt{}, err
		}
		if err = h.writeStop(ctx, req.ConversationID, record); err != nil {
			return Receipt{}, err
		}
	}
	// restore takes back the record of a stop the engine refused.
	restore := func() error {
		if !working {
			return nil
		}
		if previous == nil {
			previous = &stopRecord{Applied: true} // no stop: a zero time never counts
		}
		return h.writeStop(ctx, req.ConversationID, *previous)
	}
	var runID string
	var active bool
	var cancelled int
	var stopErr error
	switch {
	case origin == OriginSlack && h.SlackStop != nil:
		var status string
		if runID, status, err = h.Store.LatestRun(ctx, req.ConversationID); err != nil {
			return Receipt{}, err
		}
		active = status == "running"
		// Without an attached Slack service a local turn still stops here.
		if stopErr = h.SlackStop(req.ConversationID); errors.Is(stopErr, ErrTransportDisabled) {
			stopErr = nil
			if !req.Subtree {
				runID, active, stopErr = h.Engine.StopConversation(ctx, req.ConversationID, "")
			}
		}
		if req.Subtree {
			var subtreeErr error
			_, _, cancelled, subtreeErr = h.Engine.StopSubtree(ctx, req.ConversationID)
			stopErr = errors.Join(stopErr, subtreeErr)
		}
	case req.Subtree:
		runID, active, cancelled, stopErr = h.Engine.StopSubtree(ctx, req.ConversationID)
	default:
		runID, active, stopErr = h.Engine.StopConversation(ctx, req.ConversationID, req.ExpectedRunID)
		if errors.Is(stopErr, engine.ErrStaleRun) {
			if err = restore(); err != nil {
				return Receipt{}, err
			}
			status := "none"
			if runID != "" {
				if status, err = h.Store.RunStatus(ctx, runID); err != nil {
					return Receipt{}, err
				}
			}
			return Receipt{}, &StaleRunError{req.ExpectedRunID, runID, status}
		}
	}
	if working {
		record.Applied = true
		if err = h.writeStop(ctx, req.ConversationID, record); err != nil {
			return Receipt{}, err
		}
	}
	receipt.RunID, receipt.Scope = runID, StopScope
	if !active {
		receipt.Scope, receipt.RunID = StopScope[1:], ""
	}
	if cancelled > 0 {
		receipt.Scope = append(slices.Clone(receipt.Scope), StopSubagents)
	}
	if stopErr != nil {
		receipt.Detail = "stop partially failed: " + stopErr.Error()
	}
	return receipt, h.saveStop(ctx, receipt)
}

// changingAttempts bounds the observations of a subtree stop (about 1 s).
const changingAttempts = 10

func (h *Host) saveStop(ctx context.Context, receipt Receipt) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return err
	}
	h.emit(receipt.ConversationID, "snapshot", "shells", "kernel", "work", "conversations")
	return nil
}

func stoppedKey(conversation string) string { return "host/v1/stopped/" + conversation }

// instance tells this host process apart: a stop record left in progress by
// an earlier process was interrupted with it, and every run of the subtree
// with it.
var instance = newID()

// stopRecord is the latest owner stop of a conversation. It is written before
// the first effect and marked applied after the last one.
type stopRecord struct {
	At       time.Time `json:"at"`
	Instance string    `json:"instance"`
	Applied  bool      `json:"applied"`
}

func (h *Host) writeStop(ctx context.Context, conversation string, record stopRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return h.Store.PutState(context.WithoutCancel(ctx), stoppedKey(conversation), raw)
}

func (h *Host) readStop(ctx context.Context, conversation string) (*stopRecord, error) {
	raw, err := h.Store.GetState(ctx, stoppedKey(conversation))
	if err != nil || raw == nil {
		return nil, err
	}
	var record stopRecord
	if err = json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("host: invalid stop record of %s: %w", conversation, err)
	}
	return &record, nil
}

// Settlement is engine.Settlement plus the host's stop record and the last
// finished input, read in the same coherent observation. A stop in progress
// keeps the subtree unsettled ("stopping"); Stopped is true when an applied
// stop happened at or after the start of the newest run.
type Settlement struct {
	engine.Settlement
	LastWorkStatus, LastWorkError string
	Stopped                       bool
}

func (h *Host) Settlement(ctx context.Context, conversation string) (Settlement, error) {
	var out Settlement
	var record *stopRecord
	observed, err := h.Engine.Settlement(ctx, conversation, func(ctx context.Context) (err error) {
		if record, err = h.readStop(ctx, conversation); err != nil || h.Tasks == nil {
			return err
		}
		out.LastWorkStatus, out.LastWorkError, err = h.Tasks.LastWorkError(ctx, conversation)
		return err
	})
	if err != nil {
		return Settlement{}, err
	}
	out.Settlement = observed
	if record != nil {
		if !record.Applied && record.Instance == instance {
			out.Reasons = append(out.Reasons, "stopping")
			slices.Sort(out.Reasons)
		}
		out.Stopped = !record.At.IsZero() && (record.Applied || record.Instance != instance) && (observed.View.RunID == "" || observed.View.RunStartedNS <= record.At.UnixNano())
	}
	return out, nil
}

type NativeToolRequest struct {
	RequestID, ConversationID, Tool string
	On                              bool
}

// SetNativeTool turns one native tool of a root or a subagent on or off from
// its next run on.
func (h *Host) SetNativeTool(ctx context.Context, req NativeToolRequest) (Receipt, error) {
	sum := digest(CommandNativeTools, req.ConversationID, req.Tool, strconv.FormatBool(req.On))
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandNativeTools, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	origin, err := h.Origin(ctx, req.ConversationID)
	if err != nil {
		return Receipt{}, err
	}
	if origin != OriginChild {
		if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
			return Receipt{}, err
		}
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandNativeTools, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return Receipt{}, err
	}
	// Together: a retry after a crash in between would turn tools on again
	// that a later command has turned off.
	if err = h.Engine.SetNativeTool(ctx, req.ConversationID, req.Tool, req.On, map[string]json.RawMessage{requestKey(req.RequestID): raw}); err != nil {
		if errors.Is(err, engine.ErrNativeTools) {
			return Receipt{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "model")
	return receipt, nil
}

type ModelRequest struct{ RequestID, ConversationID, Provider, Model, Thinking string }

// SetModel selects the model for the next run of a root. An empty
// ConversationID changes the home default (Engine.SetDefaultModel).
func (h *Host) SetModel(ctx context.Context, req ModelRequest) (Receipt, error) {
	sum := digest(CommandModel, req.ConversationID, req.Provider, req.Model, req.Thinking)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandModel, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	if req.ConversationID == "" {
		if err = h.Engine.SetDefaultModel(ctx, req.Provider, req.Model, req.Thinking); errors.Is(err, engine.ErrDefaultNotSaved) {
			return Receipt{}, err
		}
	} else if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	} else {
		err = h.Engine.SetConversationModel(ctx, req.ConversationID, req.Provider, req.Model, req.Thinking)
	}
	if err != nil {
		// An Off between requireRoot and the catalog write is read-only, not invalid.
		if ctx.Err() != nil || errors.Is(err, store.ErrResidentNotOn) || errors.Is(err, engine.ErrResidentOff) {
			return Receipt{}, err
		}
		return Receipt{}, invalidModel(err)
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandModel, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	// Selection is idempotent: a lost receipt write is repaired by a same-ID retry.
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "model")
	return receipt, nil
}
