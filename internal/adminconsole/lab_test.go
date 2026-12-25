package adminconsole

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

const labTestID = "a12436ce-533c-4f5c-9fda-6b84f002b505"

type labFixture struct {
	LabService
	query     LabBotQuery
	writes    int
	audits    []adminstore.OpsAudit
	failAudit bool
}

func (f *labFixture) ListBots(_ context.Context, query LabBotQuery) (LabPage[LabBot], error) {
	f.query = query
	balance := "123.00"
	return LabPage[LabBot]{Items: []LabBot{{UID: "101", Note: "private-note", Revision: 7, Balance: &balance}}}, nil
}

func (*labFixture) Report(context.Context, string, int) (testlab.Report, *int, error) {
	return testlab.Report{Run: LabRun{RunID: labTestID, LastSeq: 2},
		Steps:   []testlab.Step{{Seq: 1, Evidence: testlab.Evidence{TraceID: "private-trace"}}},
		NextSeq: 1, Markdown: "fixture-secret"}, nil, nil
}

func (f *labFixture) CreateRun(_ context.Context, _ string, _ LabCreateRun) (LabRun, error) {
	f.writes++
	return LabRun{}, &LabError{Code: "bot_busy", ConflictUIDs: []string{"101", "fixture-secret"}}
}

func (f *labFixture) InsertOpsAudit(_ context.Context, audit adminstore.OpsAudit) error {
	if f.failAudit {
		return errors.New("fixture-secret")
	}
	f.audits = append(f.audits, audit)
	return nil
}

func TestLabAuthorizationAndAudit(t *testing.T) {
	const origin = "https://admin.example.invalid"
	for _, prefix := range []string{"", "/ps-devtools/admin"} {
		t.Run("mount"+prefix, func(t *testing.T) {
			fixture := new(labFixture)
			effective := runtimeconfig.BaselineSettings().TestLab
			effective.Enabled = true
			h, err := New(Options{
				Origin: origin, Lab: fixture, LabAudit: fixture,
				TestLabStatus: func() TestLabStatus {
					return TestLabStatus{State: "unavailable", Settings: effective}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			var handler http.Handler = h
			if prefix != "" {
				handler = http.StripPrefix(prefix, handler)
			}
			request := func(method, path, role, source, csrf, body string, status int) string {
				t.Helper()
				r := httptest.NewRequest(method, prefix+path, strings.NewReader(body))
				r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
				r.Header.Set(actorHeader, "alice")
				r.Header.Set(roleHeader, role)
				r.Header.Set("Origin", source)
				r.Header.Set(csrfHeader, csrf)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s %s status=%d want=%d body=%s", method, path, w.Code, status, w.Body)
				}
				return w.Body.String()
			}
			request("GET", "/lab.js", "viewer", "", "", "", 200)
			status := request("GET", "/api/lab/status", "viewer", "", "", "", 200)
			if !strings.Contains(status, `"available":false,"state":"unavailable","settings":{"enabled":true`) {
				t.Fatalf("expected the effective settings and separate availability, got %s", status)
			}
			if body := request("GET", "/api/config/current", "viewer", "", "", "", 200); !strings.Contains(body, `"test_lab_status":`+strings.TrimSpace(status)) {
				t.Fatalf("config response lacks lab status: %s", body)
			}
			bots := "/api/lab/bots?q=private-note&tag=restricted&free=true&refresh=true"
			viewer := request("GET", bots, "viewer", "", "", "", 200)
			if strings.Contains(viewer, "private-note") || strings.Contains(viewer, "balance") ||
				strings.Contains(viewer, "revision") || fixture.query != (LabBotQuery{Free: true}) {
				t.Fatalf("viewer bots=%s query=%+v", viewer, fixture.query)
			}
			if admin := request("GET", bots, "admin", "", "", "", 200); !strings.Contains(admin, "private-note") || !fixture.query.Refresh {
				t.Fatalf("admin bots=%s query=%+v", admin, fixture.query)
			}
			report := "/api/lab/report?run_id=" + labTestID
			if body := request("GET", report, "viewer", "", "", "", 200); strings.Contains(body, "steps") || strings.Contains(body, "next_seq") {
				t.Fatal(body)
			}
			if body := request("GET", report, "admin", "", "", "", 200); !strings.Contains(body, "private-trace") || strings.Contains(body, "fixture-secret") {
				t.Fatal(body)
			}
			csrf := h.csrfToken(identity{Actor: "alice", Role: "admin"})
			create := "/api/lab/runs/create"
			payload := `{"create_key":"` + labTestID + `","uids":["101"],"title":"fixture-secret","confirm_side_effect":true}`
			for _, path := range []string{create, "/api/lab/runs/stop", "/api/lab/bots/edit"} {
				request("POST", path, "viewer", origin, csrf, payload, 403)
			}
			request("POST", create, "admin", "https://wrong.invalid", csrf, payload, 403)
			request("POST", create, "admin", origin, "", payload, 403)
			request("POST", create, "admin", origin, csrf, strings.Replace(payload, "true", "false", 1), 400)
			fixture.failAudit = true
			request("POST", create, "admin", origin, csrf, payload, 503)
			if fixture.writes != 0 || len(fixture.audits) != 0 {
				t.Fatal("rejected request reached the service or audit")
			}
			fixture.failAudit = false
			body := request("POST", create, "admin", origin, csrf, payload, 409)
			if !strings.Contains(body, `"conflict_uids":["101"]`) || strings.Contains(body, "fixture-secret") {
				t.Fatal(body)
			}
			if fixture.writes != 1 || len(fixture.audits) != 2 ||
				fixture.audits[0].Outcome != "attempted" || fixture.audits[1].Outcome != "rejected" ||
				fixture.audits[1].Actor != "alice" || fixture.audits[1].Detail != "bot_busy" ||
				strings.Contains(strings.Join(fixture.audits[1].Targets, ","), "fixture-secret") {
				t.Fatalf("writes=%d audits=%+v", fixture.writes, fixture.audits)
			}
		})
	}
}
