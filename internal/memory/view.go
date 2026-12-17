package memory

import (
	"context"
	"maps"
	"sort"
	"time"
)

// View is a pinned revision plus the files its holder committed since: reads
// see the holder's own writes and deletes, but no other commit after the pin.
type View struct {
	revision, last string
	own            map[string]ownFile
}

type ownFile struct {
	content *string // nil for a deleted file
	edited  int64
}

func Pinned(revision string) View { return View{revision: revision} }

func (v View) Revision() string { return v.revision }

// LastCommit is the holder's most recent write or delete commit, or "".
func (v View) LastCommit() string { return v.last }

func (v View) Wrote(commit, path, content string) View { return v.with(commit, path, &content) }

func (v View) Deleted(commit, path string) View { return v.with(commit, path, nil) }

func (v View) with(commit, path string, content *string) View {
	own := maps.Clone(v.own)
	if own == nil {
		own = map[string]ownFile{}
	}
	own[path] = ownFile{content, time.Now().Unix()}
	return View{v.revision, commit, own}
}

// entries is the pinned tree with the view's own files applied, sorted by path.
func (v View) entries(ctx context.Context, m *Memory) ([]entry, error) {
	pinned, err := m.entries(ctx, v.revision)
	if err != nil || len(v.own) == 0 {
		return pinned, err
	}
	out := make([]entry, 0, len(pinned)+len(v.own))
	for _, e := range pinned {
		if _, ok := v.own[e.path]; !ok {
			out = append(out, e)
		}
	}
	for path, f := range v.own {
		if f.content != nil {
			out = append(out, entry{path: path, size: int64(len(*f.content)), own: f.content})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}
