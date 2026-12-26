package memory

import "context"

// ValidCommitID checks the full, lowercase Git object ID used by memory.
func ValidCommitID(s string) bool { return revisionSyntax(s) == nil }

// DescendsFrom checks that the backup still belongs to the history the owner selected.
func (m *Memory) DescendsFrom(ctx context.Context, revision, anchor string) bool {
	if revisionSyntax(revision) != nil || revisionSyntax(anchor) != nil {
		return false
	}
	_, err := m.command(ctx, nil, nil, "merge-base", "--is-ancestor", anchor, revision)
	return err == nil
}
