package testbot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type appLedgerFixture struct {
	steps        map[string]testlab.Step
	fingerprints map[string]string
	lastOp       string
}

func (l *appLedgerFixture) LookupStep(_ context.Context, _, op, _, fingerprint string) (testlab.Step, bool, error) {
	step, found := l.steps[op]
	if found && l.fingerprints[op] != fingerprint {
		return testlab.Step{}, false, testlab.ErrConflict
	}
	return step, found, nil
}

func (l *appLedgerFixture) BeginStep(_ context.Context, in testlab.StepInput) (testlab.Step, bool, error) {
	step := testlab.Step{Seq: len(l.steps) + 1, Outcome: "pending", Evidence: in.Evidence}
	l.steps[in.OpID], l.fingerprints[in.OpID], l.lastOp = step, in.Fingerprint, in.OpID
	return step, false, nil
}

func (l *appLedgerFixture) CompleteStep(_ context.Context, _ string, seq int, outcome string, evidence testlab.Evidence, _ time.Duration) error {
	l.steps[l.lastOp] = testlab.Step{Seq: seq, Outcome: outcome, Evidence: evidence}
	return nil
}

func TestLabAppTransportRecordsVersionsAndDeduplicatesAfterSessionLoss(t *testing.T) {
	const runID = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
	const mobile = "5550100001"
	ledger := &appLedgerFixture{steps: make(map[string]testlab.Step), fingerprints: make(map[string]string)}
	var headers []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		step := ledger.steps[ledger.lastOp]
		if step.Outcome != "pending" || step.Evidence.RequestID != req.Header.Get("X-TestBot-Request-ID") ||
			req.Header.Get("User-Did") != "lab-device" || req.Header.Get("User-Language") != "zh_cn" {
			t.Fatalf("dispatch missing reservation or matching device: %+v", step)
		}
		headers = append(headers, req.Header.Get("User-Agent"))
		if len(headers) == 3 {
			return nil, context.DeadlineExceeded
		}
		return jsonResponse(200, `{"success":true}`), nil
	})}
	newRun := func() *MobileRun {
		run, err := NewDevMobileRun(client, "86", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, "1234", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := run.ConfigureLab(&testlab.Store{}, []byte(strings.Repeat("k", 32)), "", ""); err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := newRun()
	run.labSessions["lab-bot"] = labSession{runID: runID, mobile: mobile, device: "lab-device", identity: Identity{UID: 7, Token: "fake-token"}}
	in := RunRequest{RunID: runID, BotID: "lab-bot", Method: "GET", Path: "/go/ps/example/check", Confirm: true, Language: "zh_cn", Platform: "ios"}
	ctx := context.Background()
	for i, version := range []string{"3.14.0.0", "3.16.0.0", "3.14.0.0"} {
		in.ClientVersion = version
		in.OpID = runID[:len(runID)-1] + string(rune('b'+i))
		out, err := run.Run.call(ctx, in, run, ledger)
		step := ledger.steps[in.OpID]
		if step.Evidence.ClientVersion != version || headers[i] != "Xs ios V"+version+" / Js V1.0.0.0 / Login V1" {
			t.Fatalf("version %q: headers=%v evidence=%+v", version, headers, step.Evidence)
		}
		if i < 2 && (err != nil || step.Outcome != "passed" || out.RequestID != step.Evidence.RequestID) {
			t.Fatalf("known response: %+v, %+v, %v", out, step, err)
		}
		if i == 2 && (!errors.Is(err, testlab.ErrBlocked) || step.Outcome != "unknown") {
			t.Fatalf("unknown response: %+v, %v", step, err)
		}
	}
	restarted := newRun()
	_, err := restarted.Run.call(ctx, in, restarted, ledger)
	var recorded testlab.AlreadyRecorded
	if !errors.As(err, &recorded) || recorded.Seq != 3 || len(headers) != 3 {
		t.Fatalf("duplicate sent again: sent=%d err=%v", len(headers), err)
	}
}

func TestLabUnsupportedProfileDoesNotSend(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(200, `{"success":true}`), nil
	})}
	run, err := NewDevMobileRun(client, "86", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, "1234", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := run.ConfigureLab(&testlab.Store{}, []byte(strings.Repeat("k", 32)), "", ""); err != nil {
		t.Fatal(err)
	}
	request := RunRequest{RunID: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", OpID: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaab", Method: "GET", Path: "/go/ps/example/check", Confirm: true}
	for _, profile := range []testlab.Profile{{Language: "en"}, {Language: "ar"}, {Platform: "android"}, {Language: "zh_cn\r\nX-Test: injected"}} {
		request.Language, request.Platform = profile.Language, profile.Platform
		if _, err := run.Call(context.Background(), request); err == nil || err.Error() != "unsupported_profile" {
			t.Fatalf("profile %+v error = %v", profile, err)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid profiles sent %d requests", calls)
	}
}

func TestClassifyLabResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body, token, outcome, code, trace string
		status                                  int
		truncated                               bool
	}{
		{name: "positive", body: `{"success":true,"trace_id":"0123456789abcdef"}`, status: 200, outcome: "passed", trace: "0123456789abcdef"},
		{name: "HTTP 200 business rejection", body: `{"success":false,"code":13,"msg":"secret"}`, status: 200, outcome: "failed", code: "13"},
		{name: "unclassified envelope", body: `{"code":0}`, status: 200, outcome: "unknown"},
		{name: "truncated", body: `{"success":true}`, status: 200, outcome: "unknown", truncated: true},
		{name: "upstream failure", body: `{"success":true}`, status: 503, outcome: "unknown"},
		{name: "credential echoed as trace", body: `{"success":false,"trace_id":"0123456789abcdef"}`, status: 200, token: "0123456789abcdef", outcome: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := testlab.Evidence{HTTPStatus: tc.status, ReasonCode: "response_unknown"}
			if got := classifyLabResponse([]byte(tc.body), tc.truncated, tc.token, &evidence); got != tc.outcome || evidence.BusinessCode != tc.code || evidence.TraceID != tc.trace {
				t.Fatalf("outcome = %q, evidence = %+v", got, evidence)
			}
		})
	}
}
