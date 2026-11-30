package tasks

import "context"

func (s *Service) rootPeers(ctx context.Context, a, b string) (bool, error) {
	if a == "" || b == "" || a == b || s.cfg.RootPeers == nil {
		return false, nil
	}
	var children int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id IN (?,?)`, a, b).Scan(&children); err != nil {
		return false, err
	}
	if children != 0 {
		return false, nil
	}
	return s.cfg.RootPeers(ctx, a, b)
}
