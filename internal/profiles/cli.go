package profiles

import (
	"errors"
	"os"
	"path/filepath"
	"sort"

	"github.com/nickspopov/stead/internal/service"
)

// Exists reports whether id is a profile under root (agents/<id>/config.json).
func Exists(root, id string) bool {
	_, err := existing(root, id)
	return err == nil
}

// IDs lists the profiles under root, default first, then by id.
func IDs(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "agents"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if Exists(root, e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		if (ids[i] == DefaultID) != (ids[j] == DefaultID) {
			return ids[i] == DefaultID
		}
		return ids[i] < ids[j]
	})
	return ids, nil
}

// SetIntent records "running" or "stopped" as the service intent of a profile
// whose host is not running; the host honours it at its next start. It fails
// with service.ErrOwned while a process owns the profile.
func SetIntent(root, id, intent string) error {
	home, err := existing(root, id)
	if err != nil {
		return err
	}
	owner, err := service.Acquire(home)
	if err != nil {
		return err
	}
	return errors.Join(owner.WriteStatus(service.Status{State: "stopped", Intent: intent}), owner.Close())
}
