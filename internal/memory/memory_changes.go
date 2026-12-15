package memory

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Changes names the committed files that differ between two revisions.
type Changes struct {
	From, To string
	// Text lists each changed path with its status, one per line; empty when
	// no file differs. It never carries file content.
	Text string
}

// ChangesAt compares the trees of two pinned revisions, so edits that cancel
// out list nothing and a deferred file whose description stayed the same is
// still listed. When Git reports from missing, Text says that the comparison
// is unavailable.
func (m *Memory) ChangesAt(ctx context.Context, from, to string) (Changes, error) {
	changes := Changes{From: from, To: to}
	if err := m.validateRepository(); err != nil {
		return changes, err
	}
	if err := m.validateRevision(ctx, to); err != nil {
		return changes, err
	}
	if from == to {
		return changes, nil
	}
	if err := revisionSyntax(from); err != nil {
		return changes, err
	}
	// Only Git's own "missing" record means the commit is gone; any other
	// failure is an error, so the caller never advances past unseen changes.
	out, err := m.command(ctx, []byte(from+"\n"), nil, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return changes, err
	}
	switch out {
	case from + " missing\n":
		changes.Text = "- Comparison unavailable: the earlier memory revision is no longer in the repository.\n"
		return changes, nil
	case from + " commit\n":
	default:
		return changes, fmt.Errorf("earlier memory revision %s is not a commit", from)
	}
	before, err := m.entries(ctx, from)
	if err != nil {
		return changes, err
	}
	after, err := m.entries(ctx, to)
	if err != nil {
		return changes, err
	}
	var lines []string
	for i, j := 0, 0; i < len(before) || j < len(after); {
		switch {
		case j == len(after) || i < len(before) && before[i].path < after[j].path:
			lines = append(lines, "- "+before[i].path+" — deleted\n")
			i++
		case i == len(before) || after[j].path < before[i].path:
			lines = append(lines, "- "+after[j].path+" — new\n")
			j++
		default:
			if before[i].oid != after[j].oid {
				lines = append(lines, "- "+after[j].path+" — changed\n")
			}
			i++
			j++
		}
	}
	var text strings.Builder
	budget := maxDeferredChars
	for i, line := range lines {
		if budget -= utf8.RuneCountInString(line); budget < 0 {
			fmt.Fprintf(&text, "- … %d more changed files\n", len(lines)-i)
			break
		}
		text.WriteString(line)
	}
	changes.Text = text.String()
	return changes, nil
}
