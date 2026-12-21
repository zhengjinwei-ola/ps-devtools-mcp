package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

func TestCandidatePreflightUsesRuntimeScope(t *testing.T) {
	startup := []PreflightRange{{Prefix: "55501000", From: 1, To: 1}}
	calls := 0
	service, err := NewDevPreflight(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("fixture lookup failed")
	})}, "99", startup)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		ranges []PreflightRange
		number string
		allow  bool
	}{
		{name: "nil uses startup scope", number: "5550100001", allow: true},
		{name: "empty rejects startup number", ranges: []PreflightRange{}, number: "5550100001"},
		{name: "replacement rejects startup number", ranges: []PreflightRange{{Prefix: "55501000", From: 2, To: 2}}, number: "5550100001"},
		{name: "replacement allows new number", ranges: []PreflightRange{{Prefix: "55501000", From: 2, To: 2}}, number: "5550100002", allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls
			ctx := runtimeconfig.Bind(context.Background(), runtimeconfig.Snapshot{Settings: runtimeconfig.Settings{TestBotRanges: tc.ranges}})
			_, err := service.Check(ctx, CandidatePreflightInput{Area: "99", Numbers: []string{tc.number}})
			if (err == nil) != tc.allow || (calls > before) != tc.allow {
				t.Fatal("candidate admission did not match runtime scope")
			}
		})
	}
}

func TestCandidatePreflightRejectsWholeInvalidBatch(t *testing.T) {
	const fixture = "5550100001"
	var overLimit []string
	for i := 0; i < 17; i++ {
		overLimit = append(overLimit, fmt.Sprintf("555010%04d", i))
	}
	p, err := NewDevPreflight(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid batch reached transport")
		return nil, nil
	})}, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, area string
		numbers    []string
		want       string
	}{
		{"empty", "99", nil, "1 to 16"},
		{"over limit", "99", overLimit, "1 to 16"},
		{"duplicate", "99", []string{fixture, fixture}, "duplicate"},
		{"format", "99", []string{fixture, "+5550100002"}, "invalid"},
		{"leading zero", "99", []string{fixture, "0550100002"}, "invalid"},
		{"area format", "+99", []string{fixture}, "invalid"},
		{"area scope", "98", []string{fixture}, "not reserved"},
		{"number scope", "99", []string{fixture, "5550100002"}, "not reserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := p.Check(context.Background(), CandidatePreflightInput{Area: tc.area, Numbers: tc.numbers})
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(out.Candidates) != 0 {
				t.Fatal("expected a rejected batch with no results")
			}
			for _, number := range tc.numbers {
				if strings.Contains(err.Error(), number) {
					t.Fatal("error leaked a number")
				}
			}
		})
	}
}

func TestCandidatePreflightUsesSignedReadOnlyLookup(t *testing.T) {
	cases := []struct {
		code       int
		body, want string
	}{
		{200, `{"success":true,"data":{"exist":false,"allow_sign_up":true,"uid":987654,"has_pass_word":true}}`, "candidate"},
		{200, `{"success":true,"data":{"exist":true,"allow_sign_up":true}}`, "exists"},
		{200, `{"success":true,"data":{"exist":false,"allow_sign_up":false}}`, "signup_disallowed"},
		{200, `{"success":true,"data":{"allow_sign_up":true}}`, "unknown"},
		{200, `{"success":true,"data":{"exist":false}}`, "unknown"},
		{200, `{"success":true,"data":{"exist":null,"allow_sign_up":true}}`, "unknown"},
		{200, `{"data":{"exist":false,"allow_sign_up":true}}`, "unknown"},
		{200, `{"success":false,"data":{"exist":false,"allow_sign_up":true}}`, "unknown"},
		{200, `not JSON`, "unknown"},
		{503, `{"success":true,"data":{"exist":false,"allow_sign_up":true}}`, "unknown"},
		{307, ``, "unknown"},
		{0, ``, "unknown"},
		{200, `{"success":true,"data":{"exist":false,"allow_sign_up":true}}`, "candidate"},
	}
	var numbers []string
	for i := range cases {
		numbers = append(numbers, fmt.Sprintf("555010%04d", i))
	}
	calls := 0
	p, err := NewDevPreflight(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if calls >= len(cases) || req.Method != http.MethodPost || req.URL.Scheme+"://"+req.URL.Host != devOrigin || req.URL.Path != "/account/mobileExist" {
			t.Fatal("unexpected request or followed redirect")
		}
		q := req.URL.Query()
		query := make(map[string]string, len(q))
		for key := range q {
			query[key] = q.Get(key)
		}
		if q.Get("package") != "sg.partying.lcb.ios" || q.Get("format") != "json" || q.Get("_timestamp") == "" || q.Get("_sign") != legacyFirewallSign(query) {
			t.Fatal("lookup did not use signed App identity")
		}
		mobile := numbers[calls]
		if err := req.ParseForm(); err != nil || len(req.PostForm) != 2 || req.PostForm.Get("area") != "99" || req.PostForm.Get("mobile") != mobile {
			t.Fatal("unexpected lookup form")
		}
		if req.Header.Get("User-Did") == "" || req.Header.Get("User-Token") != "" || req.Header.Get("User-Agent") == "" {
			t.Fatal("lookup lacked an anonymous App identity")
		}
		tc := cases[calls]
		calls++
		if tc.code == 0 {
			return nil, errors.New(mobile)
		}
		resp := jsonResponse(tc.code, tc.body)
		resp.Header = http.Header{"Location": {"https://other.invalid/account/login"}}
		return resp, nil
	})}, "99", []PreflightRange{{Prefix: "55501000", From: 0, To: len(cases) - 1}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Check(context.Background(), CandidatePreflightInput{Area: "99", Numbers: numbers})
	if err != nil || calls != len(cases) || len(out.Candidates) != len(cases) {
		t.Fatalf("lookup did not finish batch: calls=%d results=%d err=%v", calls, len(out.Candidates), err)
	}
	for i, c := range out.Candidates {
		if c.Index != i+1 || c.Status != cases[i].want {
			t.Errorf("candidate %d: index=%d status=%q; want %q", i+1, c.Index, c.Status, cases[i].want)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range append(append([]string(nil), numbers...), "987654", "has_pass_word") {
		if strings.Contains(string(raw), secret) {
			t.Fatal("lookup response leaked input or upstream data")
		}
	}
}
