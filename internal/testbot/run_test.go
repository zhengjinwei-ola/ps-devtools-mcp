package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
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
