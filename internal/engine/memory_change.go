package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/memory"
)

// memoryMutations are the capabilities that commit to memory.
var memoryMutations = []string{"memory.write", "memory.edit", "memory.append", "memory.delete"}

// memorySeenLimit bounds the record of seen files. Dropping it is safe: a
// conversation then has to read a file again before it replaces it.
const memorySeenLimit = 10_000

// memorySeen records, per conversation and path, the text memory.read last
// returned or the conversation itself last committed. It lives in memory only:
// after a restart Python variables may return, but no text counts as read.
type memorySeen struct {
	mu    sync.Mutex
	files map[memorySeenKey]memoryDigest
}

type memorySeenKey struct{ conversation, path string }

// memoryDigest identifies a file's text; the zero value means no file.
type memoryDigest [sha256.Size]byte

func digestMemory(text *string) memoryDigest {
	if text == nil {
		return memoryDigest{}
	}
	return sha256.Sum256([]byte(*text))
}

// sawMemory records what conversation id knows path to hold; nil is no file.
func (e *Engine) sawMemory(id, path string, text *string) {
	s := &e.memorySeen
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil || len(s.files) >= memorySeenLimit {
		s.files = map[memorySeenKey]memoryDigest{}
	}
	s.files[memorySeenKey{id, path}] = digestMemory(text)
}

var (
	errMemoryUnread  = errors.New("memory file not read")
	errMemoryChanged = errors.New("memory file changed")
)

// checkMemorySeen returns nil when current is what conversation id last saw
// at path, or when the file is new to everyone.
func (e *Engine) checkMemorySeen(id, path string, current *string) error {
	s := &e.memorySeen
	s.mu.Lock()
	defer s.mu.Unlock()
	seen, ok := s.files[memorySeenKey{id, path}]
	switch {
	case !ok && current != nil:
		return errMemoryUnread
	case ok && seen != digestMemory(current):
		return errMemoryChanged
	}
	return nil
}

// memoryChangeCapability is memory.write, memory.edit and memory.append. Each
// is computed from the file's current text under the memory lock, so none
// drops another conversation's change unnoticed: a whole write and a file
// created by append are refused unless the conversation has seen that text.
func (e *Engine) memoryChangeCapability(ctx context.Context, id, method string, raw json.RawMessage) (any, error) {
	if e.Memory == nil {
		return nil, errors.New("memory unavailable")
	}
	var path, message string
	var change func(current *string) (string, error)
	switch method {
	case "memory.write":
		var a struct{ Path, Content, Message string }
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, argumentError{err}
		}
		path, message = a.Path, a.Message
		change = func(current *string) (string, error) { return a.Content, e.checkMemorySeen(id, path, current) }
	case "memory.edit":
		var a struct {
			Path    string  `json:"path"`
			Old     string  `json:"old_str"`
			New     *string `json:"new_str"`
			Message string  `json:"message"`
		}
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, argumentError{err}
		}
		if a.Old == "" || a.New == nil || a.Old == *a.New {
			return nil, argumentError{errors.New("old_str must be non-empty and new_str given and different")}
		}
		path, message = a.Path, a.Message
		change = func(current *string) (string, error) { return replaceOnce(path, current, a.Old, *a.New) }
	case "memory.append":
		var a struct {
			Path    string `json:"path"`
			Text    string `json:"text"`
			Message string `json:"message"`
		}
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, argumentError{err}
		}
		if strings.TrimSpace(a.Text) == "" {
			return nil, argumentError{errors.New("text must be non-empty")}
		}
		path, message = a.Path, a.Message
		change = func(current *string) (string, error) {
			if current == nil {
				return withNewline(a.Text), e.checkMemorySeen(id, path, nil)
			}
			return withNewline(*current) + withNewline(a.Text), nil
		}
	}
	if strings.TrimSpace(message) == "" {
		message = "Update agent memory"
	}
	if err := e.agreementGuard(ctx, id, method, path); err != nil {
		return nil, err
	}
	var content string
	revision, err := pinnedCommit(ctx, func() (string, error) {
		// An edit of a text the conversation has not seen leaves its record
		// alone: a later whole write must still be refused.
		var seen bool
		revision, text, err := e.Memory.Update(ctx, path, withWriter(message, id), func(current *string) (string, error) {
			seen = e.checkMemorySeen(id, path, current) == nil
			return change(current)
		})
		if err == nil && seen {
			e.sawMemory(id, path, &text)
		}
		content = text
		return revision, err
	}, func(v memory.View, commit string) memory.View { return v.Wrote(commit, path, content) })
	switch {
	case errors.Is(err, errMemoryUnread):
		return nil, fmt.Errorf("%s: %s exists, and this conversation has not read it with memory.read since the host started. Nothing was written. Read it, then write; for a small change use memory.edit or memory.append", method, path)
	case errors.Is(err, errMemoryChanged):
		return nil, fmt.Errorf("%s: %s changed after this conversation last read or wrote it%s. Nothing was written. Read it again in your next step, because reads in this step can still show the old text, and redo the change; for a small change use memory.edit or memory.append", method, path, e.lastMemoryCommit(ctx, path))
	case err != nil:
		return nil, err
	}
	if err = e.memoryCommitted(ctx, id); err != nil {
		return nil, err
	}
	return struct {
		Revision   string `json:"revision"`
		Path       string `json:"path"`
		Characters int    `json:"characters"`
	}{revision, path, utf8.RuneCountInString(content)}, nil
}

// replaceOnce replaces the one place where old occurs in current;
// overlapping places count as several.
func replaceOnce(path string, current *string, old, replacement string) (string, error) {
	if current == nil {
		return "", fmt.Errorf("memory.edit: %s does not exist; create it with memory.write or memory.append", path)
	}
	at := strings.Index(*current, old)
	if at < 0 {
		return "", fmt.Errorf("memory.edit: old_str is not in the current text of %s. Nothing was written. It may have changed: read it again in your next step", path)
	}
	if strings.Contains((*current)[at+1:], old) {
		return "", fmt.Errorf("memory.edit: old_str occurs more than once in %s. Nothing was written. Include more of the text around it", path)
	}
	return (*current)[:at] + replacement + (*current)[at+len(old):], nil
}

// withNewline ends non-empty text with a newline.
func withNewline(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

// lastMemoryCommit names the newest commit of path for an error, or is "".
func (e *Engine) lastMemoryCommit(ctx context.Context, path string) string {
	head, err := e.Memory.Revision(ctx)
	if err != nil {
		return ""
	}
	commits, err := e.Memory.LogAt(ctx, head, path, 1)
	if err != nil || len(commits) == 0 {
		return ""
	}
	subject, _, _ := strings.Cut(commits[0].Message, "\n")
	return fmt.Sprintf(" (commit %s, %q)", short(commits[0].Hash), clipText(subject, 80))
}

// memoryCommitted follows every memory commit of conversation id.
func (e *Engine) memoryCommitted(ctx context.Context, id string) error {
	e.observe(Event{Kind: EventMemoryCommitted})
	e.noteMemoryChange(context.WithoutCancel(ctx))
	return e.noteReflectorCommit(ctx, id)
}
