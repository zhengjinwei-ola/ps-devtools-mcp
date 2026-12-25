package testlab

import "time"

type Policy struct {
	Enabled           bool
	Concurrency       int
	DefaultBudget     int
	MaxBudget         int
	RequestsPerMinute int
	IdleTimeout       time.Duration
	Retention         time.Duration
}

func (s *Store) SetPolicy(policy Policy) {
	if policy.Concurrency == 0 {
		policy.Concurrency = 4
	}
	if policy.DefaultBudget == 0 {
		policy.DefaultBudget = 16
	}
	if policy.MaxBudget == 0 {
		policy.MaxBudget = 64
	}
	if policy.RequestsPerMinute == 0 {
		policy.RequestsPerMinute = 64
	}
	if policy.IdleTimeout == 0 {
		policy.IdleTimeout = 30 * time.Minute
	}
	if policy.Retention == 0 {
		policy.Retention = 30 * 24 * time.Hour
	}
	s.policy.Store(&policy)
}

func (s *Store) currentPolicy() Policy {
	if p := s.policy.Load(); p != nil {
		return *p
	}
	return Policy{Enabled: true, Concurrency: 4, DefaultBudget: 16, MaxBudget: 64, RequestsPerMinute: 64, IdleTimeout: 30 * time.Minute, Retention: 30 * 24 * time.Hour}
}

func (s *Store) Accepting() bool {
	return s != nil && s.currentPolicy().Enabled
}
