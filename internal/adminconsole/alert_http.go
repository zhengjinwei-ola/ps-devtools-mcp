package adminconsole

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// probeOutcome records the latest moduleHealth result per probe name so the
// alert engine reads cached state instead of running live probes inline.
type probeOutcome struct {
	enabled bool
	ok      bool
	errText string
}

type probeOutcomeStore struct {
	mu    sync.Mutex
	items map[string]probeOutcome
}

func newProbeOutcomeStore() probeOutcomeStore {
	return probeOutcomeStore{items: map[string]probeOutcome{}}
}

func (s *probeOutcomeStore) set(name string, outcome probeOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[name] = outcome
}

func (s *probeOutcomeStore) get(name string) probeOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[name]
}

// alerts evaluates registered probes and returns the current alert list.
// GET is viewer+admin; evaluation reads cached probe outcomes only.
func (h *Handler) alerts(w http.ResponseWriter, r *http.Request) {
	h.syncProbeRules()
	writeJSON(w, http.StatusOK, map[string]any{"alerts": h.alertsEngine.evaluate(time.Now().UTC())})
}

// syncProbeRules wires module probes into the engine exactly once per probe.
// moduleHealth stores each probe outcome so rules fire on sustained failures
// (minFor) and stay quiet for disabled modules.
func (h *Handler) syncProbeRules() {
	h.alertsEngine.mu.Lock()
	defer h.alertsEngine.mu.Unlock()
	for _, probe := range h.opts.Operations.Probes {
		key := probe.Name
		if h.alertsEngine.probeWired[key] {
			continue
		}
		h.alertsEngine.probeWired[key] = true
		store := &h.probeOutcomes
		h.alertsEngine.rules = append(h.alertsEngine.rules, registeredRule{
			rule:   AlertRule{Key: "probe:" + probe.Name, Target: probe.Name, Severity: "warn"},
			minFor: 2 * time.Minute,
			check: func() (bool, string) {
				outcome := store.get(probe.Name)
				return probeAlertCheck(outcome.enabled, outcome.ok, outcome.errText)
			},
		})
	}
}

// alertAcknowledge admin-confirms an alert and optionally silences it for a
// bounded, instance-local duration. Acknowledgment is recorded as an ops event
// (audit-backed persistence waits for T13).
func (h *Handler) alertAcknowledge(w http.ResponseWriter, r *http.Request, user identity) {
	var body struct {
		Key           string `json:"key"`
		Target        string `json:"target"`
		SilenceForSec int    `json:"silence_for_sec,omitempty"`
	}
	if !readBody(w, r, &body) {
		return
	}
	if body.Key == "" || body.Target == "" || len(body.Key)+len(body.Target) > 192 ||
		strings.ContainsAny(body.Key+body.Target, "\x00\r\n") || body.SilenceForSec < 0 || body.SilenceForSec > 86400 {
		writeError(w, http.StatusBadRequest, "invalid_alert")
		return
	}
	now := time.Now().UTC()
	acknowledged := h.alertsEngine.acknowledge(body.Key, body.Target, user.Actor, now)
	silenced := false
	if acknowledged && body.SilenceForSec > 0 {
		silenced = h.alertsEngine.silence(body.Key, body.Target, now.Add(time.Duration(body.SilenceForSec)*time.Second), now)
	}
	if acknowledged {
		h.recordEvent("alert", body.Key+":"+body.Target, "acknowledge:"+user.Actor)
	}
	writeJSON(w, http.StatusOK, map[string]any{"acknowledged": acknowledged, "silenced": silenced})
}
