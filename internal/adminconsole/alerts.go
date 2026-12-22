package adminconsole

import (
	"fmt"
	"sync"
	"time"
)

// T09 alerts: a private in-memory rule engine over existing read-only
// signals (module health probes + monitor snapshot). No persistence, no
// external notifications; acknowledgment and silencing stay instance-local.
// Cross-restart history/silence persistence deliberately waits for T13.

type AlertRule struct {
	Key      string `json:"key"`
	Target   string `json:"target"`
	Severity string `json:"severity"`
}

type Alert struct {
	AlertRule
	State       string     `json:"state"`
	FirstSeenAt *time.Time `json:"first_seen_at,omitempty"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	Detail      string     `json:"detail,omitempty"`
	AckedAt     *time.Time `json:"acked_at,omitempty"`
	AckedBy     string     `json:"acked_by,omitempty"`
	SilencedTo  *time.Time `json:"silenced_to,omitempty"`
}

// alertEngine evaluates registered boolean probes on demand and keeps a
// bounded state machine per rule: normal → firing → (acked/silenced) → normal.
type alertEngine struct {
	mu         sync.Mutex
	rules      []registeredRule
	states     map[string]*Alert
	probeWired map[string]bool
}

type registeredRule struct {
	rule   AlertRule
	check  func() (firing bool, detail string)
	minFor time.Duration
}

func newAlertEngine() *alertEngine {
	return &alertEngine{states: map[string]*Alert{}, probeWired: map[string]bool{}}
}

func (e *alertEngine) register(rule AlertRule, minFor time.Duration, check func() (bool, string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rules = append(e.rules, registeredRule{rule: rule, check: check, minFor: minFor})
}

// evaluate runs every probe and transitions state machines. Firing requires
// the condition to hold for minFor since firstSeenAt (flap suppression);
// recovery immediately resolves.
func (e *alertEngine) evaluate(now time.Time) []Alert {
	e.mu.Lock()
	defer e.mu.Unlock()
	live := map[string]bool{}
	for _, entry := range e.rules {
		key := entry.rule.Key + ":" + entry.rule.Target
		live[key] = true
		firing, detail := entry.check()
		state := e.states[key]
		if firing {
			if state == nil {
				e.states[key] = &Alert{AlertRule: entry.rule, State: "pending", FirstSeenAt: &now, LastSeenAt: &now, Detail: detail}
				continue
			}
			state.LastSeenAt = &now
			state.Detail = detail
			if state.State == "pending" && state.FirstSeenAt != nil && now.Sub(*state.FirstSeenAt) >= entry.minFor {
				state.State = "firing"
			}
			if state.State == "resolved" {
				// A firing rule that recovered then fired again starts fresh.
				state.State = "pending"
				state.FirstSeenAt = &now
				state.AckedAt = nil
				state.AckedBy = ""
			}
		} else if state != nil && state.State != "normal" && state.State != "resolved" {
			// Recovery must be observed without samples missing; the monitor
			// gap flag is handled by the caller marking probes unavailable,
			// which keeps firing (unknown pauses evaluation instead).
			state.State = "resolved"
			state.LastSeenAt = &now
			state.Detail = ""
		}
	}
	for key := range e.states {
		if !live[key] {
			delete(e.states, key)
		}
	}
	alerts := make([]Alert, 0, len(e.states))
	for _, state := range e.states {
		if state.State == "normal" {
			continue
		}
		if state.SilencedTo != nil && !now.Before(*state.SilencedTo) {
			state.SilencedTo = nil
		}
		alerts = append(alerts, *state)
	}
	return alerts
}

func (e *alertEngine) acknowledge(key, target, actor string, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.states[key+":"+target]
	if state == nil {
		return false
	}
	state.AckedAt = &now
	state.AckedBy = actor
	return true
}

func (e *alertEngine) silence(key, target string, until time.Time, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.states[key+":"+target]
	if state == nil || !until.After(now) || until.Sub(now) > 24*time.Hour {
		return false
	}
	state.SilencedTo = &until
	return true
}

// probeAlertCheck adapts a module probe into an alert rule: the probe is
// enabled but unhealthy for minFor → firing. Disabled modules never fire.
func probeAlertCheck(enabled, ok bool, errText string) (bool, string) {
	if !enabled {
		return false, ""
	}
	if ok {
		return false, ""
	}
	return true, fmt.Sprintf("probe unhealthy: %s", errText)
}
