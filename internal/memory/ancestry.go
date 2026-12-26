package memory

import "context"

// DescendsFrom checks that the backup still belongs to the history the owner selected.
func (m *Memory) DescendsFrom(ctx context.Context, revision, anchor string) bool {
	if revisionSyntax(revision) != nil || revisionSyntax(anchor) != nil {
		return false
	}
	_, err := m.command(ctx, nil, nil, "merge-base", "--is-ancestor", anchor, revision)
	return err == nil
}
