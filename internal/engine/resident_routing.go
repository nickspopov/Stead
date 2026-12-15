package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// residentRoutingFile is the whole backup: the two policy flags and their
// scope, never routes, channels, messages, credentials or allowlists.
type residentRoutingFile struct {
	Conversation string              `json:"conversation"`
	Epoch        int64               `json:"epoch"`
	SavedAt      string              `json:"savedAt"`
	Slack        store.ResidentSlack `json:"slack"`
}

const maxResidentRoutingFileBytes = 4096

// residentStopMu serializes BeginResidentStop. A store holds one Resident, and
// a stop attempt holds it only for a read, a small file write and one
// transaction.
var residentStopMu sync.Mutex

// residentStopRead runs between the state read and the backup write of a
// stop attempt; tests replace it to interleave attempts.
var residentStopRead = func() {}

func (e *Engine) residentRoutingDir() (string, error) {
	if !filepath.IsAbs(e.Config.BoardHome) {
		return "", errors.New("agent home is not configured")
	}
	return filepath.Join(e.Config.BoardHome, "resident"), nil
}

func residentRoutingPath(dir string, epoch int64) string {
	return filepath.Join(dir, fmt.Sprintf("slack-routing-%d.json", epoch))
}

func privateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must be a directory private to the owner (mode 0700), not a symlink", dir)
	}
	return nil
}

// writeResidentRoutingBackup atomically writes the backup of epoch and returns
// its path. Each epoch has its own file, so it never replaces an earlier one.
func (e *Engine) writeResidentRoutingBackup(id string, epoch int64, slack store.ResidentSlack) (string, error) {
	dir, err := e.residentRoutingDir()
	if err != nil {
		return "", err
	}
	if err = os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err = privateDir(dir); err != nil {
		return "", err
	}
	path := residentRoutingPath(dir, epoch)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	data, err := json.MarshalIndent(residentRoutingFile{Conversation: id, Epoch: epoch, SavedAt: time.Now().UTC().Format(time.RFC3339), Slack: slack}, "", "  ")
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, ".slack-routing-*.tmp")
	if err != nil {
		return "", err
	}
	_, err = file.Write(append(data, '\n'))
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	return path, errors.Join(d.Sync(), d.Close())
}

// ResidentRoutingNote returns the host note for a backup from an earlier
// epoch that the Resident at epoch has not been shown, and the accepted state
// that records it as shown; empty when there is none.
func (e *Engine) ResidentRoutingNote(ctx context.Context, id string, epoch int64) (string, map[string]json.RawMessage, error) {
	backup, noted, err := e.Store.ResidentRoutingBackup(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if backup.Conversation != id || backup.Epoch >= epoch || noted >= backup.Epoch {
		return "", nil, nil
	}
	note := fmt.Sprintf("When you turned off, Slack DMs and mentions stopped routing to you and the previous routing settings were saved to %s. Nothing was restored when you turned on; restore them only if the owner asks.", backup.Path)
	return note, map[string]json.RawMessage{store.ResidentRoutingNotedKey: json.RawMessage(strconv.FormatInt(backup.Epoch, 10))}, nil
}

// RestoreResidentRouting applies the last useful backup to Resident id, On at
// epoch. It sets only the two policy flags and refuses to replace routing set
// since the backup.
func (e *Engine) RestoreResidentRouting(ctx context.Context, id string, epoch int64) (store.ResidentSlack, error) {
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return store.ResidentSlack{}, err
	}
	if state.Mode != store.ResidentOn || state.Epoch != epoch {
		return store.ResidentSlack{}, ErrResidentOff
	}
	backup, _, err := e.Store.ResidentRoutingBackup(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return store.ResidentSlack{}, errors.New("resident routing: there is no backup to restore")
	}
	if err != nil {
		return store.ResidentSlack{}, err
	}
	dir, err := e.residentRoutingDir()
	if err != nil {
		return store.ResidentSlack{}, err
	}
	if backup.Conversation != id || backup.Epoch >= epoch || backup.Path != residentRoutingPath(dir, backup.Epoch) {
		return store.ResidentSlack{}, fmt.Errorf("resident routing: backup %s is not this Resident's backup in %s", backup.Path, dir)
	}
	saved, err := readResidentRoutingBackup(dir, backup.Path)
	if err != nil {
		return store.ResidentSlack{}, fmt.Errorf("resident routing: %w", err)
	}
	if saved.Conversation != id || saved.Epoch != backup.Epoch {
		return store.ResidentSlack{}, fmt.Errorf("resident routing: %s belongs to another Resident or epoch", backup.Path)
	}
	current := state.Settings.Slack
	if current == saved.Slack {
		return current, nil
	}
	if current != (store.ResidentSlack{}) {
		return store.ResidentSlack{}, fmt.Errorf("resident routing: Slack routing was set after the backup (dm=%t, mentions=%t); it was not replaced: %w",
			current.DM, current.Mentions, store.ErrInvalidState)
	}
	next := state.Settings
	next.Slack = saved.Slack
	if err = e.Store.UpdateResidentSettings(ctx, id, epoch, state.Settings, next); err != nil {
		return store.ResidentSlack{}, err
	}
	return saved.Slack, nil
}

func readResidentRoutingBackup(dir, path string) (residentRoutingFile, error) {
	var saved residentRoutingFile
	if err := privateDir(dir); err != nil {
		return saved, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return saved, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil {
		return saved, err
	} else if !info.Mode().IsRegular() || info.Size() > maxResidentRoutingFileBytes {
		return saved, fmt.Errorf("%s is not a regular backup file", path)
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxResidentRoutingFileBytes))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&saved); err != nil {
		return saved, fmt.Errorf("%s: %w", path, err)
	}
	return saved, nil
}
