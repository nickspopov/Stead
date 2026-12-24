// Package kernel owns one persistent CPython subprocess. It is not a sandbox.
package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/skills"
)

const (
	MaxFrameBytes      = 8 * 1024 * 1024
	MaxCodeBytes       = 256 * 1024
	MaxOutputBytes     = 64 * 1024
	MaxCheckpointBytes = 5 * 1024 * 1024
	MaxHostBytes       = 256 * 1024
	// MaxBoardHostBytes bounds board.* calls. A board.read carries 1 MiB of board
	// content, 256 KiB of UI state and 256 KiB of published data, which older
	// versions stored HTML-escaped at up to six times that size.
	MaxBoardHostBytes = 3072 * 1024
	MaxPendingCalls   = 128
)

var ErrClosed = errors.New("kernel is closed; start a new kernel")

// Result distinguishes Python exceptions (Error) from transport failures.
type Result struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Value  string `json:"value"`
	Error  string `json:"error"`
}

// Checkpoint contains only JSON data. Bindings describe names of standard
// library modules, their classes and functions, and pathlib paths; versions
// without them ignore the field. Omitted names could not be described or
// exceeded the size budget. User functions, objects and tasks are not saved.
type Checkpoint struct {
	Version   int                        `json:"version"`
	Variables map[string]json.RawMessage `json:"variables"`
	Bindings  map[string]json.RawMessage `json:"bindings,omitempty"`
	Omitted   []string                   `json:"omitted"`
}

// SkillRefresh reports imports without resetting live Python state. Changed
// snapshots require an explicit restart; import failures remain visible warnings.
type SkillRefresh struct {
	Warnings        []SkillWarning `json:"warnings"`
	Fingerprint     string         `json:"fingerprint"`
	RestartRequired bool           `json:"restart_required"`
	Stdout          string         `json:"stdout"`
	Stderr          string         `json:"stderr"`
	Error           string         `json:"error"`
}

type SkillWarning struct {
	Name    string `json:"name,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Handler serves Python stead.call/acall concurrently. It must be safe for
// concurrent calls, honor ctx, and must not recursively execute this Kernel.
// Host operations are not a sandbox or credential boundary.
type Handler func(ctx context.Context, method string, arguments json.RawMessage) (json.RawMessage, error)

type wireRequest struct {
	ID         uint64                 `json:"id"`
	Method     string                 `json:"method"`
	Code       *string                `json:"code,omitempty"`
	Checkpoint *Checkpoint            `json:"checkpoint,omitempty"`
	Modules    *[]skills.PythonModule `json:"modules,omitempty"`
}

type wireResponse struct {
	Kind       string          `json:"kind"`
	ID         uint64          `json:"id"`
	Result     *Result         `json:"result"`
	Checkpoint *Checkpoint     `json:"checkpoint"`
	Restored   bool            `json:"restored"`
	Unbound    []string        `json:"unbound"`
	Error      string          `json:"error"`
	CallID     uint64          `json:"callId"`
	Method     string          `json:"method"`
	Arguments  json.RawMessage `json:"arguments"`
	Skills     *SkillRefresh   `json:"skills"`
}

type Kernel struct {
	cmd       *exec.Cmd
	requests  *os.File
	responses *os.File
	gate      chan struct{}
	done      chan struct{}
	waitDone  chan struct{}
	stopOnce  sync.Once
	sequence  uint64
	handlerMu sync.RWMutex
	handler   Handler
}

// Start uses ctx only for startup. Execute has its own cancellation context.
// pythonExecutable must select CPython >=3.11. The script is launched isolated
// from PYTHON* configuration and with a credential-filtered host environment.
func Start(ctx context.Context, pythonExecutable, scriptPath string) (*Kernel, error) {
	return StartInDirectory(ctx, pythonExecutable, scriptPath, "")
}

// StartInDirectory starts a worker with its own initial working directory.
// An empty directory inherits the host cwd. It never changes the host cwd.
// extraEnv entries (KEY=value) are trusted host settings added to the filtered environment.
func StartInDirectory(ctx context.Context, pythonExecutable, scriptPath, directory string, extraEnv ...string) (*Kernel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if directory != "" && !filepath.IsAbs(directory) {
		return nil, errors.New("kernel working directory must be absolute")
	}
	requestRead, requestWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	responseRead, responseWrite, err := os.Pipe()
	if err != nil {
		requestRead.Close()
		requestWrite.Close()
		return nil, err
	}
	cmd := exec.Command(pythonExecutable, "-I", "-u", scriptPath)
	cmd.Dir = directory
	cmd.Env = append(WorkerEnvironment(), extraEnv...)
	cmd.ExtraFiles = []*os.File{requestRead, responseWrite}
	// stdout/stderr are deliberately not protocol channels. Cell output is
	// captured in the worker, including raw writes to descriptors 1 and 2.
	configureProcess(cmd)
	if err := cmd.Start(); err != nil {
		requestRead.Close()
		requestWrite.Close()
		responseRead.Close()
		responseWrite.Close()
		return nil, fmt.Errorf("start Python kernel: %w", err)
	}
	requestRead.Close()
	responseWrite.Close()
	k := &Kernel{cmd: cmd, requests: requestWrite, responses: responseRead,
		gate: make(chan struct{}, 1), done: make(chan struct{}), waitDone: make(chan struct{})}
	k.gate <- struct{}{}
	go func() { _ = cmd.Wait(); close(k.waitDone) }()
	ready := make(chan error, 1)
	go func() {
		var message struct {
			Kind    string `json:"kind"`
			Version int    `json:"version"`
			Error   string `json:"error"`
		}
		data, err := readFrame(k.responses)
		if err == nil {
			err = json.Unmarshal(data, &message)
		}
		if err == nil && (message.Kind != "ready" || message.Version != 1) {
			err = fmt.Errorf("invalid kernel handshake: %s", message.Error)
		}
		ready <- err
	}()
	select {
	case <-ctx.Done():
		k.stop()
		<-ready
		return nil, ctx.Err()
	case err := <-ready:
		if err != nil {
			k.stop()
			return nil, fmt.Errorf("kernel startup: %w", err)
		}
		return k, nil
	}
}

// SetHandler installs the host capability dispatcher. A nil handler disables
// host calls. Python receives failures as RuntimeError without losing its state.
func (k *Kernel) SetHandler(handler Handler) {
	k.handlerMu.Lock()
	defer k.handlerMu.Unlock()
	k.handler = handler
}

// Execute serializes cells. Cancellation or a protocol error kills and reaps the
// process group before returning. That Kernel stays closed; no cell is replayed.
func (k *Kernel) Execute(ctx context.Context, code string) (Result, error) {
	if len(code) > MaxCodeBytes {
		return Result{}, fmt.Errorf("code exceeds %d bytes", MaxCodeBytes)
	}
	response, err := k.call(ctx, wireRequest{Method: "execute", Code: &code})
	if err != nil {
		return Result{}, err
	}
	return *response.Result, nil
}

// Save copies supported data into a bounded checkpoint; it never executes hooks
// or replays cells. The caller owns durable storage of the returned data.
func (k *Kernel) Save(ctx context.Context) (Checkpoint, error) {
	response, err := k.call(ctx, wireRequest{Method: "save"})
	if err != nil {
		return Checkpoint{}, err
	}
	return *response.Checkpoint, nil
}

// Restore only accepts a fresh kernel, before any execution or previous restore.
// Unsupported data is rejected atomically; omitted names are not recreated. It
// returns the bindings that this Python could not provide.
func (k *Kernel) Restore(ctx context.Context, checkpoint Checkpoint) (unbound []string, err error) {
	data, err := encodeJSON(checkpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid checkpoint: %w", err)
	}
	if len(data) > MaxCheckpointBytes {
		return nil, errors.New("checkpoint exceeds size bound")
	}
	response, err := k.call(ctx, wireRequest{Method: "restore", Checkpoint: &checkpoint})
	return response.Unbound, err
}

// RefreshSkills imports one configured snapshot in the worker environment. It
// never installs dependencies, reloads modules, or replays cells. Call before
// execution; a changed snapshot is reported rather than applied to a live kernel.
func (k *Kernel) RefreshSkills(ctx context.Context, modules []skills.PythonModule) (SkillRefresh, error) {
	if modules == nil {
		modules = []skills.PythonModule{}
	}
	data, err := encodeJSON(modules)
	if err != nil {
		return SkillRefresh{}, err
	}
	if len(data) > MaxCheckpointBytes {
		return SkillRefresh{}, errors.New("skill snapshot exceeds size bound")
	}
	response, err := k.call(ctx, wireRequest{Method: "refreshSkills", Modules: &modules})
	if err != nil {
		return SkillRefresh{}, err
	}
	return *response.Skills, nil
}

func (k *Kernel) call(ctx context.Context, request wireRequest) (wireResponse, error) {
	if err := ctx.Err(); err != nil {
		return wireResponse{}, err
	}
	select {
	case <-ctx.Done():
		return wireResponse{}, ctx.Err()
	case <-k.done:
		return wireResponse{}, ErrClosed
	case <-k.gate:
	}
	defer func() { k.gate <- struct{}{} }()
	select {
	case <-k.done:
		return wireResponse{}, ErrClosed
	default:
	}
	if err := ctx.Err(); err != nil {
		return wireResponse{}, err
	}
	k.sequence++
	request.ID = k.sequence
	type outcome struct {
		response wireResponse
		err      error
	}
	completed := make(chan outcome, 1)
	go func() {
		response, err := k.exchange(ctx, request)
		completed <- outcome{response, err}
	}()
	select {
	case <-ctx.Done():
		k.stop()
		<-completed
		return wireResponse{}, ctx.Err()
	case <-k.done:
		k.stop()
		<-completed
		return wireResponse{}, ErrClosed
	case outcome := <-completed:
		if err := ctx.Err(); err != nil {
			k.stop()
			return wireResponse{}, err
		}
		if outcome.err != nil {
			k.stop()
			return wireResponse{}, fmt.Errorf("kernel transport: %w", outcome.err)
		}
		if outcome.response.Error != "" {
			return wireResponse{}, fmt.Errorf("kernel %s: %s", request.Method, outcome.response.Error)
		}
		return outcome.response, nil
	}
}

// exchange has one frame reader and one reply writer. Handler completion never
// blocks the reader, and only this coordinator may publish callback replies.
func (k *Kernel) exchange(ctx context.Context, request wireRequest) (wireResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	data, err := encodeJSON(request)
	if err == nil {
		err = writeFrame(k.requests, data)
	}
	if err != nil {
		return wireResponse{}, err
	}
	type incoming struct {
		response wireResponse
		err      error
	}
	frames := make(chan incoming, 1)
	go func() {
		for {
			data, err := readFrame(k.responses)
			var response wireResponse
			if err == nil {
				err = json.Unmarshal(data, &response)
			}
			select {
			case frames <- incoming{response, err}:
			case <-ctx.Done():
				return
			}
			if err != nil || response.Kind != "call" {
				return
			}
		}
	}()
	type hostResult struct {
		id   uint64
		data []byte
		err  error
	}
	replies := make(chan hostResult, MaxPendingCalls)
	pending := make(map[uint64]bool)
	var lastCallID uint64
	for {
		select {
		case <-ctx.Done():
			return wireResponse{}, ctx.Err()
		case <-k.done:
			return wireResponse{}, ErrClosed
		case reply := <-replies:
			if reply.err != nil {
				return wireResponse{}, reply.err
			}
			if err := writeFrame(k.requests, reply.data); err != nil {
				return wireResponse{}, err
			}
			delete(pending, reply.id)
		case frame := <-frames:
			if frame.err != nil {
				return wireResponse{}, frame.err
			}
			response := frame.response
			if response.ID != request.ID {
				return wireResponse{}, errors.New("invalid kernel response id")
			}
			if response.Kind == "call" && request.Method == "execute" {
				if err := validateHostCall(response); err != nil {
					return wireResponse{}, err
				}
				if response.CallID <= lastCallID || len(pending) >= MaxPendingCalls {
					return wireResponse{}, errors.New("duplicate host call or too many outstanding calls")
				}
				lastCallID = response.CallID
				pending[response.CallID] = true
				go func(call wireResponse) {
					data, err := k.serveHostCall(ctx, call)
					select {
					case replies <- hostResult{call.CallID, data, err}:
					case <-ctx.Done():
					}
				}(response)
				continue
			}
			if response.Kind != "" || len(pending) != 0 {
				return wireResponse{}, errors.New("invalid kernel response kind or undrained host calls")
			}
			return response, validateResponse(request.Method, response)
		}
	}
}

func validateResponse(method string, response wireResponse) error {
	if response.Error != "" {
		if method == "execute" || len(response.Error) > MaxOutputBytes {
			return errors.New("invalid kernel operation error")
		}
		return nil
	}
	switch method {
	case "execute":
		if response.Result == nil {
			return errors.New("missing kernel execution result")
		}
		for _, field := range []string{response.Result.Stdout, response.Result.Stderr, response.Result.Value, response.Result.Error} {
			if len(field) > MaxOutputBytes {
				return errors.New("kernel output exceeds bound")
			}
		}
	case "save":
		if response.Checkpoint == nil || response.Checkpoint.Version != 1 {
			return errors.New("invalid checkpoint response")
		}
		data, err := encodeJSON(response.Checkpoint)
		if err != nil || len(data) > MaxCheckpointBytes {
			return errors.New("checkpoint exceeds size bound")
		}
	case "refreshSkills":
		if response.Skills == nil {
			return errors.New("missing skill refresh response")
		}
		for _, field := range []string{response.Skills.Stdout, response.Skills.Stderr, response.Skills.Error} {
			if len(field) > MaxOutputBytes {
				return errors.New("skill import output exceeds bound")
			}
		}
		warnings, err := encodeJSON(response.Skills.Warnings)
		if err != nil || len(warnings) > MaxOutputBytes {
			return errors.New("skill warnings exceed bound")
		}
		if response.Skills.Fingerprint != "" && len(response.Skills.Fingerprint) != 64 {
			return errors.New("invalid skill fingerprint")
		}
	case "restore":
		if !response.Restored {
			return errors.New("missing restore acknowledgement")
		}
	default:
		return errors.New("unknown kernel operation")
	}
	return nil
}

// hostBound is the argument and result bound of one host call.
func hostBound(method string) int {
	if strings.HasPrefix(method, "board.") {
		return MaxBoardHostBytes
	}
	return MaxHostBytes
}

func validateHostCall(call wireResponse) error {
	if call.CallID == 0 || call.Method == "" || len(call.Method) > 128 || len(call.Arguments) > hostBound(call.Method) ||
		len(call.Arguments) == 0 || call.Arguments[0] != '{' {
		return errors.New("invalid host call")
	}
	return nil
}

func (k *Kernel) serveHostCall(ctx context.Context, call wireResponse) ([]byte, error) {
	k.handlerMu.RLock()
	handler := k.handler
	k.handlerMu.RUnlock()
	var result json.RawMessage
	var handlerErr error
	if handler == nil {
		handlerErr = errors.New("host capabilities are not configured")
	} else {
		handlerCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		type outcome struct {
			value json.RawMessage
			err   error
		}
		finished := make(chan outcome, 1)
		go func() {
			value, err := handler(handlerCtx, call.Method, call.Arguments)
			finished <- outcome{value, err}
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-k.done:
			return nil, ErrClosed
		case response := <-finished:
			result, handlerErr = response.value, response.err
		}
	}
	if handlerErr == nil {
		if len(result) == 0 {
			result = json.RawMessage("null")
		}
		if bound := hostBound(call.Method); len(result) > bound {
			handlerErr = fmt.Errorf("%s: the result is too large (%d bytes, limit %d)", call.Method, len(result), bound)
		} else if !json.Valid(result) {
			handlerErr = fmt.Errorf("%s: the host result is invalid JSON", call.Method)
		}
	}
	reply := struct {
		Kind   string          `json:"kind"`
		ID     uint64          `json:"id"`
		CallID uint64          `json:"callId"`
		Result json.RawMessage `json:"result,omitempty"`
		Error  string          `json:"error,omitempty"`
	}{Kind: "callResult", ID: call.ID, CallID: call.CallID, Result: result}
	if handlerErr != nil {
		reply.Result = nil
		reply.Error = boundedError(handlerErr.Error())
	}
	return encodeJSON(reply)
}

func boundedError(message string) string {
	const suffix = "\n[output truncated]"
	message = strings.ToValidUTF8(message, "\ufffd")
	if len(message) <= MaxOutputBytes {
		return message
	}
	prefix := []byte(message[:MaxOutputBytes-len(suffix)])
	// Drop a possibly split final UTF-8 sequence before appending the marker.
	text := string(bytes.ToValidUTF8(prefix, nil))
	return text + suffix
}

// EncodeCheckpoint encodes a checkpoint for storage without HTML escaping, so
// the stored bytes are the size Restore measures.
func EncodeCheckpoint(checkpoint Checkpoint) ([]byte, error) {
	return encodeJSON(checkpoint)
}

func encodeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func (k *Kernel) stop() {
	k.stopOnce.Do(func() {
		close(k.done)
		_ = k.requests.Close()
		killProcessGroup(k.cmd)
		<-k.waitDone
		_ = k.responses.Close()
	})
}

// Close is idempotent and also interrupts an in-flight cell.
func (k *Kernel) Close() error { k.stop(); return nil }

// PID is the worker process id, which is also its process group.
func (k *Kernel) PID() int { return k.cmd.Process.Pid }

// WorkerEnvironment returns the restricted environment for local agent processes.
func WorkerEnvironment() []string {
	allowed := map[string]bool{"HOME": true, "TMPDIR": true,
		"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TZ": true}
	var environment []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if allowed[name] {
			environment = append(environment, entry)
		}
	}
	return append(environment, "PATH="+hostPath(os.Getenv("PATH"), os.Getenv("HOME")))
}

// hostPath preserves explicit command precedence while filling the paths missing
// from launchd's noninteractive environment. It never reads shell profiles.
func hostPath(inherited, home string) string {
	paths := append(filepath.SplitList(inherited),
		"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "/usr/local/sbin")
	if home != "" {
		paths = append(paths, filepath.Join(home, ".local", "bin"))
	}
	paths = append(paths, "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	seen := make(map[string]bool)
	var unique []string
	for _, path := range paths {
		if !seen[path] {
			seen[path] = true
			unique = append(unique, path)
		}
	}
	return strings.Join(unique, string(os.PathListSeparator))
}

func readFrame(reader io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > MaxFrameBytes {
		return nil, errors.New("protocol frame length out of bounds")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, err
	}
	return data, nil
}

func writeFrame(writer io.Writer, data []byte) error {
	if len(data) == 0 || len(data) > MaxFrameBytes {
		return errors.New("protocol frame length out of bounds")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	if err := writeAll(writer, header[:]); err != nil {
		return err
	}
	return writeAll(writer, data)
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
