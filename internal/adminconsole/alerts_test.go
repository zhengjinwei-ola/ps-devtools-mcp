package adminconsole

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAlertEngineFlapSuppressionAndRecovery(t *testing.T) {
	engine := newAlertEngine()
	firing := true
	engine.register(AlertRule{Key: "probe", Target: "mysql", Severity: "warn"}, 5*time.Minute, func() (bool, string) {
		return firing, "down"
	})
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	// t0: first failure → pending, not firing yet (flap suppression).
	alerts := engine.evaluate(base)
	if len(alerts) != 1 || alerts[0].State != "pending" {
		t.Fatalf("first evaluate = %#v", alerts)
	}
	// t+4m: still pending.
	alerts = engine.evaluate(base.Add(4 * time.Minute))
	if alerts[0].State != "pending" {
		t.Fatalf("suppression failed: %#v", alerts)
	}
	// t+5m: crosses the threshold → firing.
	alerts = engine.evaluate(base.Add(5 * time.Minute))
	if alerts[0].State != "firing" {
		t.Fatalf("did not fire after minFor: %#v", alerts)
	}
	// Acknowledge does not change state; recovery resolves.
	if !engine.acknowledge("probe", "mysql", "alice", base.Add(6*time.Minute)) {
		t.Fatal("acknowledge failed")
	}
	firing = false
	alerts = engine.evaluate(base.Add(7 * time.Minute))
	if alerts[0].State != "resolved" || alerts[0].AckedBy != "alice" {
		t.Fatalf("recovery = %#v", alerts)
	}
	// Recovery fires only once: further healthy evaluations keep resolved.
	alerts = engine.evaluate(base.Add(8 * time.Minute))
	if alerts[0].State != "resolved" {
		t.Fatalf("recovery repeated: %#v", alerts)
	}
	// A renewed failure restarts the pending window from scratch.
	firing = true
	alerts = engine.evaluate(base.Add(9 * time.Minute))
	if alerts[0].State != "pending" || alerts[0].AckedBy != "" {
		t.Fatalf("refire = %#v", alerts)
	}
}

func TestAlertSilenceExpiresAndBounds(t *testing.T) {
	engine := newAlertEngine()
	firing := true
	engine.register(AlertRule{Key: "cpu", Target: "host", Severity: "critical"}, time.Minute, func() (bool, string) {
		return firing, "90%"
	})
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	engine.evaluate(base)
	engine.evaluate(base.Add(time.Minute))
	if !engine.silence("cpu", "host", base.Add(2*time.Hour).Add(time.Minute), base.Add(2*time.Hour)) {
		t.Fatal("silence rejected")
	}
	alerts := engine.evaluate(base.Add(2*time.Hour + time.Minute))
	if alerts[0].SilencedTo != nil {
		t.Fatalf("silence did not expire: %#v", alerts)
	}
	// Over-long silence is rejected.
	if engine.silence("cpu", "host", base.Add(25*time.Hour), base) {
		t.Fatal("25h silence accepted")
	}
	// Unknown rule cannot be acknowledged.
	if engine.acknowledge("missing", "target", "bob", base) {
		t.Fatal("unknown alert acknowledged")
	}
	firing = false
}

func TestProbeAlertCheck(t *testing.T) {
	if firing, _ := probeAlertCheck(false, false, "x"); firing {
		t.Fatal("disabled probe fired")
	}
	if firing, _ := probeAlertCheck(true, true, ""); firing {
		t.Fatal("healthy probe fired")
	}
	firing, detail := probeAlertCheck(true, false, "timeout")
	if !firing || !strings.Contains(detail, "timeout") {
		t.Fatalf("unhealthy probe = %v %q", firing, detail)
	}
}

func TestAlertAcknowledgeHandlerRequiresAdminAndCSRF(t *testing.T) {
	const origin = "https://admin.example.invalid"
	ops := &opsFixture{}
	h, err := New(Options{Origin: origin, Store: ops, Operations: Operations{Processes: ops}})
	if err != nil {
		t.Fatal(err)
	}
	h.alertsEngine.register(AlertRule{Key: "probe", Target: "db", Severity: "warn"}, time.Minute, func() (bool, string) {
		return true, "down"
	})
	h.alertsEngine.evaluate(time.Now().UTC())

	// Viewer gets write_forbidden from the global gate.
	w := httptestRequest(h, "POST", "/api/alerts/acknowledge", `{"key":"probe","target":"db"}`, "bob", "viewer", false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("viewer ack = %d %s", w.Code, w.Body.String())
	}
	// Admin without CSRF is rejected.
	w = httptestRequest(h, "POST", "/api/alerts/acknowledge", `{"key":"probe","target":"db"}`, "alice", "admin", false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing csrf = %d %s", w.Code, w.Body.String())
	}
	// Admin with CSRF succeeds.
	w = httptestRequest(h, "POST", "/api/alerts/acknowledge", `{"key":"probe","target":"db"}`, "alice", "admin", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"acknowledged":true`) {
		t.Fatalf("admin ack = %d %s", w.Code, w.Body.String())
	}
	// The GET list reflects the acknowledgment.
	w = httptestRequest(h, "GET", "/api/alerts", "", "carol", "viewer", false)
	var payload struct {
		Alerts []Alert `json:"alerts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Alerts) != 1 || payload.Alerts[0].AckedBy != "alice" {
		t.Fatalf("alerts list = %#v", payload.Alerts)
	}
}
