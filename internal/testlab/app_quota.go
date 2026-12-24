package testlab

import (
	"context"
	"time"
)

// ReserveLegacyApp shares the admission lock with persisted Lab App steps.
func (s *Store) ReserveLegacyApp(ctx context.Context) error {
	s.appGate.Lock()
	defer s.appGate.Unlock()
	if err := s.checkAppQuota(ctx, s.db); err != nil {
		return err
	}
	s.legacyAppTimes = append(s.legacyAppTimes, time.Now())
	return nil
}

// The caller holds appGate until the admission is recorded.
func (s *Store) checkAppQuota(ctx context.Context, db rowQuerier) error {
	now := time.Now()
	if now.Before(s.appCooldownUntil) {
		return ErrRateLimited
	}
	cutoff := now.Add(-time.Minute)
	expired := 0
	for expired < len(s.legacyAppTimes) && !s.legacyAppTimes[expired].After(cutoff) {
		expired++
	}
	s.legacyAppTimes = s.legacyAppTimes[:copy(s.legacyAppTimes, s.legacyAppTimes[expired:])]
	var recent int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ps_devtools_lab_step
		WHERE started_at > UTC_TIMESTAMP(6) - INTERVAL 1 MINUTE AND kind='app'`).Scan(&recent); err != nil {
		return ErrUnavailable
	}
	if recent+len(s.legacyAppTimes) >= 64 {
		return ErrRateLimited
	}
	return nil
}
