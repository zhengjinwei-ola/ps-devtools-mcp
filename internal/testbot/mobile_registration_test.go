package testbot

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestMobileRegistrationFlow(t *testing.T) {
	const password = "synthetic-new-password"
	paths := []string{"/account/mobileExist", "/account/sendVerifyCode", "/go/ps/account/mobileRegister", "/account/setPassword", "/account/passwordLogin"}
	for _, tc := range []struct {
		name  string
		fail  int
		stage string
	}{
		{"success", 0, "verify_password_login"}, {"send failure", 2, "request_code"}, {"registration failure", 3, "go_register"}, {"set failure", 4, "set_password"}, {"wrong UID", 5, "verify_password_login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, device := 0, ""
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if calls >= len(paths) || req.URL.Path != paths[calls] || req.Method != http.MethodPost || req.URL.Scheme+"://"+req.URL.Host != devOrigin {
					t.Fatalf("unexpected request at step %d: %s", calls, req.URL.Path)
				}
				calls++
				if err := req.ParseForm(); err != nil {
					t.Fatal("invalid form")
				}
				if calls == 2 {
					device = req.Header.Get("User-Did")
				}
				if calls >= 2 && (device == "" || req.Header.Get("User-Did") != device || req.Header.Get("User-Tag") != device) {
					t.Fatal("device changed")
				}
				if calls == tc.fail {
					if calls == 5 {
						return jsonResponse(200, `{"success":true,"data":{"uid":8,"token":"login-token"}}`), nil
					}
					return jsonResponse(200, `{"success":false,"msg":"upstream-secret"}`), nil
				}
				switch calls {
				case 1:
					return jsonResponse(200, `{"success":true,"data":{"exist":false,"allow_sign_up":true}}`), nil
				case 2:
					return jsonResponse(200, `{"success":true}`), nil
				case 3:
					if req.URL.Query().Get("format") != "json" || req.Form.Get("code") != fixtureCode || req.Form.Get("mobile") != "5550100001" || req.Form.Get("area") != "99" || req.Header.Get("User-Token") != "" {
						t.Fatal("bad registration request")
					}
					return jsonResponse(200, `{"success":true,"data":{"uid":7,"token":"register-token"}}`), nil
				case 4:
					if req.Header.Get("User-Token") != "register-token" || req.Form.Get("password") != sha1Hex(password) || req.Form.Get("password2") != sha1Hex(password) {
						t.Fatal("bad set password request")
					}
					return jsonResponse(200, `{"success":true}`), nil
				default:
					if req.Header.Get("User-Token") != "" || req.Form.Get("password") != sha1Hex(password) {
						t.Fatal("bad password login request")
					}
					return jsonResponse(200, `{"success":true,"data":{"uid":7,"token":"login-token"}}`), nil
				}
			})}
			run, err := NewDevMobileRun(client, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, fixtureCode, password)
			if err != nil {
				t.Fatal(err)
			}
			in := MobileEnrollmentInput{Mobile: "5550100001", Mode: "register"}
			bot, err := run.EnrollMobile(context.Background(), in)
			wantCalls := tc.fail
			if wantCalls == 0 {
				wantCalls = len(paths)
			}
			if (err == nil) != (tc.fail == 0) || calls != wantCalls {
				t.Fatalf("enroll error=%v calls=%d", err, calls)
			}
			report := run.Report()
			if len(report.Steps) == 0 || report.Steps[len(report.Steps)-1].Stage != tc.stage {
				t.Fatalf("unexpected stages: %+v", report.Steps)
			}
			if wantCalls >= 4 && (len(report.Bots) != 1 || report.Bots[0].UID != 7) {
				t.Fatal("lost registered UID")
			}
			if err == nil && (bot.UID != 7 || run.identities[bot.ID].Token != "login-token") {
				t.Fatal("expected verified bot session")
			}
			if err == nil {
				_, err := run.Call(context.Background(), RunRequest{BotID: bot.ID, Method: http.MethodPost, Path: "/account/setPassword", Confirm: true})
				if err == nil || calls != wantCalls {
					t.Fatal("generic App requests must not gain access to first-password route")
				}
			}
			if err != nil && len(run.identities) != 0 {
				t.Fatal("failed enrollment exposed a usable session")
			}
			for _, secret := range []string{password, sha1Hex(password), fixtureCode, "register-token", "login-token", "5550100001", "upstream-secret"} {
				if strings.Contains(report.Markdown(), secret) || (err != nil && strings.Contains(err.Error(), secret)) {
					t.Fatal("sensitive value leaked")
				}
			}
			if _, err := run.EnrollMobile(context.Background(), in); err == nil || calls != wantCalls {
				t.Fatal("registration replay reached upstream")
			}
		})
	}
}

func TestMobileRunWithoutRegistrationPassword(t *testing.T) {
	const existing = "5550100002"
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if err := req.ParseForm(); err != nil {
			t.Fatal("invalid form")
		}
		switch req.URL.Path {
		case "/account/mobileExist":
			if req.Form.Get("mobile") == existing {
				return jsonResponse(200, `{"success":true,"data":{"exist":true,"allow_sign_up":true}}`), nil
			}
			return jsonResponse(200, `{"success":true,"data":{"exist":false,"allow_sign_up":true}}`), nil
		case "/account/passwordLogin":
			return jsonResponse(200, `{"success":true,"data":{"uid":7,"token":"login-token"}}`), nil
		default:
			t.Fatalf("unexpected upstream mutation: %s", req.URL.Path)
			return nil, nil
		}
	})}
	run, err := NewDevMobileRun(client, "99", []PreflightRange{{Prefix: "55501000", From: 1, To: 2}}, fixtureCode, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: "5550100001", Mode: "register"}); err == nil || calls != 1 {
		t.Fatal("missing registration password must stop before SMS")
	}
	if _, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: existing, Mode: "register"}); err == nil || calls != 2 {
		t.Fatal("existing account must not be registered again")
	}
	bot, err := run.EnrollMobile(context.Background(), MobileEnrollmentInput{Mobile: existing, Mode: "auto", Password: "synthetic-existing-password"})
	if err != nil || bot.UID != 7 || calls != 4 {
		t.Fatal("existing account must still be able to log in")
	}
}
