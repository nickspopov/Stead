package store

import (
	"context"
	"fmt"
)

// Version changes whenever the database commits a change. The service uses
// one connection, so total_changes() counts its own writes and data_version
// counts commits by other connections or processes. Equal versions around a
// series of reads mean no commit happened in between.
func (s *Store) Version(ctx context.Context) (string, error) {
	var changes, version int64
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&changes); err != nil {
		return "", err
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d", changes, version), nil
}
