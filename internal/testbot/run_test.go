package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

type enrollmentStub struct {
	calls []string
	fail  bool
}

func (s *enrollmentStub) RequestCode(_ context.Context, account, device string) error {
	s.calls = append(s.calls, "code:"+account+":"+device)
	if s.fail {
		return errors.New("upstream secret")
	}
	return nil
}
func (s *enrollmentStub) RegisterAndLogin(_ context.Context, account, device, code string) (Identity, error) {
	s.calls = append(s.calls, "login:"+account+":"+device+":"+code)
	return Identity{UID: uint64(len(s.calls)), Token: "secret-token"}, nil
}

func TestRunEnrollmentByMobileSupportsRegisterAndLoginModes(t *testing.T) {
	// RED: chat-number enrollment must select register/login without using the legacy pool.
	stub := &mobileEnrollmentStub{}
	run, err := NewMobileRun(stub, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, "582901")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: "5550100001", Password: "pw", Mode: "register"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: "5550100002", Password: "pw", Mode: "login"}); err != nil {
		t.Fatal(err)
	}
	if len(stub.codes) != 1 || len(stub.passwords) != 1 {
		t.Fatalf("codes=%d passwords=%d", len(stub.codes), len(stub.passwords))
	}
}

func TestRunEnrollmentOutsideRangeRejectsAllModesWithoutUpstream(t *testing.T) {
	stub := &mobileEnrollmentStub{}
	run, err := NewMobileRun(stub, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, "582901")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []MobileEnrollmentInput{
		{Mobile: "5550100099", Password: "pw", Mode: "register"},
		{Mobile: "5550100099", Password: "pw", Mode: "login"},
		{Mobile: "5550100099", Password: "pw", Mode: "auto"},
		{Mobile: "5550100099", Mode: "auto"},
		{Mobile: "5550100099", Mode: "login"},
	} {
		if _, err := run.EnrollMobile(context.Background(), in); err == nil {
			t.Fatal("expected rejection")
		}
	}
	if len(stub.codes) != 0 || len(stub.passwords) != 0 || len(stub.lookups) != 0 {
		t.Fatal("unauthorized mobile reached upstream")
	}
}

func TestRunEnrollmentUsesPublishedScopeForRegistrationAndLogin(t *testing.T) {
	stub := &mobileEnrollmentStub{}
	run, err := NewMobileRun(stub, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, "123456")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty := runtimeconfig.Bind(ctx, runtimeconfig.Snapshot{Settings: runtimeconfig.Settings{TestBotRanges: []PreflightRange{}}})
	for _, mode := range []string{"login", "register", "auto"} {
		if _, err := run.EnrollMobile(empty, MobileEnrollmentInput{Mobile: "5550100001", Mode: mode, Password: "fixture"}); err == nil {
			t.Fatalf("empty scope allowed %s", mode)
		}
	}
	replacement := runtimeconfig.Bind(ctx, runtimeconfig.Snapshot{Settings: runtimeconfig.Settings{
		TestBotRanges: []PreflightRange{{Prefix: "55501000", From: 3, To: 3}, {Prefix: "55501000", From: 5, To: 5}},
	}})
	for _, mobile := range []string{"5550100001", "5550100004"} {
		if _, err := run.EnrollMobile(replacement, MobileEnrollmentInput{Mobile: mobile, Mode: "login", Password: "fixture"}); err == nil {
			t.Fatal("single-number ranges did not replace startup scope exactly")
		}
	}
	if len(stub.lookups)+len(stub.codes)+len(stub.passwords) != 0 {
		t.Fatal("rejected requests reached upstream")
	}
	if _, err := run.EnrollMobile(replacement, MobileEnrollmentInput{Mobile: "5550100005", Mode: "login", Password: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if len(stub.lookups) != 0 || len(stub.codes) != 0 || len(stub.passwords) != 1 {
		t.Fatal("explicit login must use password authentication only")
	}
	if _, err := run.EnrollMobile(replacement, MobileEnrollmentInput{Mobile: "5550100003", Mode: "register"}); err != nil {
		t.Fatal(err)
	}
	if len(stub.lookups) != 1 || len(stub.codes) != 1 {
		t.Fatal("registration did not use the existing verification flow")
	}
}

type mobileEnrollmentStub struct {
	codes, passwords, lookups []string
	loginErr                  error
}

func TestMobilePasswordFailureDoesNotRegister(t *testing.T) {
	stub := &mobileEnrollmentStub{loginErr: errors.New("rejected password")}
	run, err := NewMobileRun(stub, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "1234")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: "5550100001", Mode: "login", Password: "fixture"}); err == nil {
		t.Fatal("expected login rejection")
	}
	if len(stub.lookups) != 0 || len(stub.codes) != 0 || len(stub.passwords) != 1 || len(run.Report().Bots) != 0 {
		t.Fatal("failed password login fell back to registration or established a session")
	}
}

func TestMobileSessionFollowsPublishedScopeWithLabDisabled(t *testing.T) {
	stub := &mobileEnrollmentStub{}
	run, err := NewMobileRun(stub, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "1234")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bot, err := run.EnrollMobile(ctx, MobileEnrollmentInput{Mobile: "5550100001", Mode: "login", Password: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if !run.legacySessionAuthorized(ctx, bot.ID) {
		t.Fatal("startup scope did not authorize the session")
	}
	disabled := runtimeconfig.Bind(ctx, runtimeconfig.Snapshot{Settings: runtimeconfig.Settings{TestBotRanges: []PreflightRange{}}})
	if run.legacySessionAuthorized(disabled, bot.ID) {
		t.Fatal("published empty scope did not revoke the mobile session")
	}
	if !run.legacySessionAuthorized(ctx, bot.ID) || len(run.Report().Bots) != 1 {
		t.Fatal("scope change discarded the session or its report")
	}
}

func (s *mobileEnrollmentStub) registrationReady() bool { return true }
func (s *mobileEnrollmentStub) setInitialPassword(context.Context, string, Identity) error {
	return nil
}
func (s *mobileEnrollmentStub) verifyInitialPassword(context.Context, string, string) (Identity, error) {
	return Identity{UID: 1, Token: "verified-token"}, nil
}

func (s *mobileEnrollmentStub) RequestCode(context.Context, string, string) error {
	s.codes = append(s.codes, "code")
	return nil
}
func (s *mobileEnrollmentStub) RegisterAndLogin(context.Context, string, string, string) (Identity, error) {
	return Identity{UID: 1, Token: "token"}, nil
}
func (s *mobileEnrollmentStub) LoginWithPassword(context.Context, string, string, string) (Identity, error) {
	s.passwords = append(s.passwords, "password")
	if s.loginErr != nil {
		return Identity{}, s.loginErr
	}
	return Identity{UID: 2, Token: "token2"}, nil
}
func (s *mobileEnrollmentStub) Lookup(context.Context, string) (string, error) {
	s.lookups = append(s.lookups, "lookup")
	if len(s.lookups) == 1 {
		return "candidate", nil
	}
	return "exists", nil
}

func TestRunEnrollmentAndReport(t *testing.T) {
	stub := &enrollmentStub{}
	run, err := NewRun([]string{"fixture-a", "fixture-b", "fixture-c"}, "test-code", stub)
	if err != nil {
		t.Fatal(err)
	}
	a, err := run.Enroll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := run.Enroll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID || a.UID == b.UID || len(stub.calls) != 4 || !strings.HasPrefix(stub.calls[0], "code:fixture-a:") || !strings.HasSuffix(stub.calls[1], ":test-code") {
		t.Fatalf("unexpected enrollment: %+v %+v", a, b)
	}
	stub.fail = true
	if _, err := run.Enroll(context.Background()); err == nil || strings.Contains(err.Error(), "upstream secret") || len(stub.calls) != 5 {
		t.Fatal("failed code request did not stop enrollment or leaked upstream error")
	}
	report := run.Report()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Bots) != 2 || len(report.Steps) != 5 || report.Steps[4].Outcome != "failed" || report.Steps[4].Stage != "request_code" {
		t.Fatalf("report = %+v", report)
	}
	for _, secret := range []string{"fixture-a", "test-code", "secret-token", "upstream secret"} {
		if strings.Contains(string(raw), secret) || strings.Contains(report.Markdown(), secret) {
			t.Fatal("report leaked sensitive data")
		}
	}
	for _, fragment := range []string{a.ID, b.ID, "request_code", "failed", "未验证清理"} {
		if !strings.Contains(report.Markdown(), fragment) {
			t.Fatalf("Markdown report missing %q", fragment)
		}
	}
	if _, err := run.Enroll(context.Background()); err == nil || len(stub.calls) != 5 {
		t.Fatal("exhausted pool must not make more requests")
	}
}
