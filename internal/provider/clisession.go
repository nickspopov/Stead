package provider

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/nickspopov/stead/internal/store"
)

// cliConversations serialises the steps of each conversation, so a native CLI
// session is never driven by two processes, and tracks evicted processes that
// are still exiting: a new process must not resume their session before they
// are gone.
type cliConversations struct {
	mu      sync.Mutex
	busy    map[string]chan struct{}
	reaping map[string]chan struct{}
}

// lock waits until no other step and no exiting process uses the conversation.
func (c *cliConversations) lock(ctx context.Context, conversation string) (func(), error) {
	for {
		unlock, wait := c.acquire(conversation)
		if unlock != nil {
			return unlock, nil
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// tryLock is lock without waiting.
func (c *cliConversations) tryLock(conversation string) (func(), bool) {
	unlock, _ := c.acquire(conversation)
	return unlock, unlock != nil
}

// acquire takes the conversation, or returns what to wait for.
func (c *cliConversations) acquire(conversation string) (func(), <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if wait := c.busy[conversation]; wait != nil {
		return nil, wait
	}
	if wait := c.reaping[conversation]; wait != nil {
		return nil, wait
	}
	if c.busy == nil {
		c.busy = map[string]chan struct{}{}
	}
	held := make(chan struct{})
	c.busy[conversation] = held
	return func() {
		c.mu.Lock()
		delete(c.busy, conversation)
		c.mu.Unlock()
		close(held)
	}, nil
}

// evicting marks the conversation's process as exiting until done is called.
// The provider calls it under the lock that removes the process from its
// parked set, so a step that finds no parked process sees the mark.
func (c *cliConversations) evicting(conversation string) (done func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reaping == nil {
		c.reaping = map[string]chan struct{}{}
	}
	gone := make(chan struct{})
	c.reaping[conversation] = gone
	return func() {
		c.mu.Lock()
		delete(c.reaping, conversation)
		c.mu.Unlock()
		close(gone)
	}
}

// evicted waits until an evicted process of the conversation is gone.
func (c *cliConversations) evicted(ctx context.Context, conversation string) error {
	c.mu.Lock()
	gone := c.reaping[conversation]
	c.mu.Unlock()
	if gone == nil {
		return nil
	}
	select {
	case <-gone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// seenHash hashes what a native session has seen, part by part.
func seenHash(parts ...[]byte) string {
	h := sha256.New()
	for _, part := range parts {
		_ = binary.Write(h, binary.BigEndian, uint64(len(part)))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fileFingerprint identifies a regular file and its content state: device,
// inode, size and modification time. A copy or a restore gets another inode;
// a later write changes size or time. Empty when there is no such file.
func fileFingerprint(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano())
}

// conversationDir creates dir, a conversation's own directory, and refuses
// one that is not a real directory, such as a symlink.
func conversationDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a directory", dir)
	}
	return err
}

// removeDeleted cleans up after deleted conversations. For each of the
// provider's records whose conversation is gone, remove deletes the files the
// CLI keeps for that session, then the conversation's dir under root and the
// record go; a failure keeps the record, so a later call retries. Dirs under
// root of other deleted conversations go too. Conversations with a step, a
// parked or an exiting process are skipped, and only real directories under
// root are removed: a symlink is never followed.
func (c *cliConversations) removeDeleted(ctx context.Context, sessions *store.Store, provider, root string, parked func(string) bool, remove func(store.CLISession) error) error {
	orphans, err := sessions.OrphanCLISessions(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, record := range orphans {
		if record.Provider != provider {
			continue
		}
		errs = append(errs, c.cleanup(record.Conversation, parked, func() error {
			if remove != nil {
				if err := remove(record); err != nil {
					return err
				}
			}
			if err := removeRealDir(filepath.Join(root, record.Conversation)); err != nil {
				return err
			}
			return sessions.DeleteCLISession(ctx, record.Conversation, provider)
		}))
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return errors.Join(errs...)
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		conversation := entry.Name()
		if !entry.IsDir() {
			continue
		}
		found, err := sessions.ConversationExists(ctx, conversation)
		if err != nil {
			return err
		}
		_, owned, err := sessions.CLISession(ctx, conversation, provider)
		if err != nil {
			return err
		}
		if found || owned {
			continue
		}
		errs = append(errs, c.cleanup(conversation, parked, func() error { return removeRealDir(filepath.Join(root, conversation)) }))
	}
	return errors.Join(errs...)
}

// cleanup runs remove unless the conversation has a step, a parked or an
// exiting process.
func (c *cliConversations) cleanup(conversation string, parked func(string) bool, remove func() error) error {
	unlock, ok := c.tryLock(conversation)
	if !ok {
		return nil
	}
	defer unlock()
	if parked(conversation) {
		return nil
	}
	return remove()
}

func removeRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}
