package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
)

const (
	// spillThreshold leaves room for the bridge envelope below the host result bound.
	spillThreshold = kernel.MaxHostBytes - 1024
	// spillRetentionBytes bounds the spill files of an agent home; the oldest go first.
	spillRetentionBytes = 256 << 20
)

// spillName matches the files spill creates: os.CreateTemp replaces * with digits,
// and the nanosecond prefix sorts names oldest first.
var spillName = regexp.MustCompile(`^spill-[0-9]{19}-[0-9]+\.json$`)

// spillMu serializes saving and pruning, so pruning never sees a file being written.
var spillMu sync.Mutex

// spilledResult replaces a host result too large for the bridge. The file holds
// the exact JSON the call would have returned.
type spilledResult struct {
	ResultFile spillFile `json:"result_file"`
	Note       string    `json:"note"`
}

type spillFile struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

func checkSpillSize(size int) error {
	if size > spillRetentionBytes {
		return fmt.Errorf("result exceeds the %d-byte spill budget", spillRetentionBytes)
	}
	return nil
}

// spill saves data in a private file under <agent home>/spill and returns its
// description as the host result.
func (e *Engine) spill(data []byte, note string) (spilledResult, error) {
	if err := checkSpillSize(len(data)); err != nil {
		return spilledResult{}, err
	}
	if !filepath.IsAbs(e.Config.BoardHome) {
		return spilledResult{}, errors.New("agent home is not configured")
	}
	dir := filepath.Join(e.Config.BoardHome, "spill")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return spilledResult{}, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return spilledResult{}, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return spilledResult{}, fmt.Errorf("%s must be a directory private to the owner (mode 0700), not a symlink", dir)
	}
	spillMu.Lock()
	defer spillMu.Unlock()
	file, err := os.CreateTemp(dir, fmt.Sprintf("spill-%d-*.json", time.Now().UnixNano()))
	if err != nil {
		return spilledResult{}, err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return spilledResult{}, err
	}
	pruneSpill(dir, filepath.Base(file.Name()))
	return spilledResult{ResultFile: spillFile{Path: file.Name(), Bytes: len(data)}, Note: note}, nil
}

// pruneSpill removes the oldest spill files, never keep, until they fit
// spillRetentionBytes. Other entries are left alone. Failures only delay retention.
func pruneSpill(dir, keep string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("spill retention", "error", err)
		return
	}
	var files []os.DirEntry
	var sizes []int64
	var total int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !spillName.MatchString(entry.Name()) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, entry)
			sizes = append(sizes, info.Size())
			total += info.Size()
		}
	}
	for i, entry := range files {
		if total <= spillRetentionBytes {
			return
		}
		if entry.Name() == keep {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			slog.Warn("spill retention", "error", err)
			continue
		}
		total -= sizes[i]
	}
}
