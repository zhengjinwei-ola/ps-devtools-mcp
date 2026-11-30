package testbot

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const fixtureCode = "582901"

func TestDevPasswordLoginContract(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if req.Method != http.MethodPost || req.URL.Path != "/account/passwordLogin" || req.URL.Query().Get("package") != "sg.partying.lcb.ios" || req.Header.Get("User-Did") != "test-device" || req.Form.Get("area") != "99" || req.Form.Get("mobile") != "5550100001" || req.Form.Get("password") != sha1Hex("synthetic-password") || req.Form.Has("code") {
			t.Fatalf("unexpected password login request: method=%s path=%s package=%t did=%t area=%t mobile=%t password=%t code=%t", req.Method, req.URL.Path, req.URL.Query().Get("package") == "sg.partying.lcb.ios", req.Header.Get("User-Did") == "test-device", req.Form.Get("area") == "99", req.Form.Get("mobile") == "5550100001", req.Form.Get("password") == sha1Hex("synthetic-password"), req.Form.Has("code"))
		}
		return jsonResponse(200, `{"success":true,"data":{"uid":7,"token":"test-token"}}`), nil
	})}
	identity, err := newDevAccountClient(client, "99").LoginWithPassword(context.Background(), "5550100001", "test-device", "synthetic-password")
	if err != nil || identity.UID != 7 || identity.Token != "test-token" {
		t.Fatal("expected authenticated test identity")
	}
}

func TestDevRunIsolatesBotSessions(t *testing.T) {
	devices := map[string]string{}
	tokens := map[string]string{}
	calls := 0
	var appVersions []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Scheme+"://"+req.URL.Host != devOrigin {
			t.Fatal("unexpected origin")
		}
		device := req.Header.Get("User-Did")
		switch req.URL.Path {
		case "/account/sendVerifyCode":
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if req.Form.Get("type") != "PhoneCodeType.register" || req.Header.Get("User-Token") != "" {
				t.Fatal("incorrect verification request")
			}
			devices[req.Form.Get("mobile")] = device
			return jsonResponse(200, `{"success":true,"data":"ok"}`), nil
		case "/account/login":
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if device == "" || devices[req.Form.Get("mobile")] != device || req.Form.Get("code") != fixtureCode {
				t.Fatal("incorrect login order, device or code")
			}
			token := fmt.Sprintf("internal-token-%d", calls)
			tokens[device] = token
			return jsonResponse(200, fmt.Sprintf(`{"success":true,"data":{"uid":%d,"token":%q}}`, calls, token)), nil
		case "/go/ps/example/check", "/profile/example/check":
			appVersions = append(appVersions, req.Header.Get("User-Agent"))
			if token := tokens[device]; token == "" || req.Header.Get("User-Token") != token {
				t.Fatal("mismatched bot session")
			}
			data, err := io.ReadAll(req.Body)
			if err != nil || string(data) != `{"nested":{"value":7}}` {
				t.Fatalf("invalid nested JSON: %s, %v", data, err)
			}
			return jsonResponse(200, `{"err_code":0}`), nil
		default:
			t.Fatalf("unexpected path %s", req.URL.Path)
			return nil, nil
		}
	})}
	run, err := NewDevRun(client, "99", []string{"5550100001", "5550100002"}, fixtureCode, "/go/ps/", "/profile/")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/go/ps/example/check", "/profile/example/check"} {
		bot, err := run.Enroll(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		in := RunRequest{BotID: bot.ID, Method: "POST", Path: path, JSON: `{"nested":{"value":7}}`, Confirm: true}
		for _, version := range []string{"3.14.0.0", ""} {
			in.ClientVersion = version
			out, err := run.Call(context.Background(), in)
			if err != nil || out.StatusCode != 200 || out.RequestID == "" {
				t.Fatalf("call: %+v %v", out, err)
			}
		}
	}
	if got := strings.Join(appVersions, "|"); got != strings.Join([]string{
		"Xs ios V3.14.0.0 / Js V1.0.0.0 / Login V1", "Xs ios V3.8.0.0 / Js V1.0.0.0 / Login V1",
		"Xs ios V3.14.0.0 / Js V1.0.0.0 / Login V1", "Xs ios V3.8.0.0 / Js V1.0.0.0 / Login V1",
	}, "|") {
		t.Fatalf("unexpected App User-Agent sequence: %s", got)
	}
	for _, version := range []string{"3.14.0", "V3.14.0.0", "3.256.0.0", "3.014.0.0", "3.14.0.0\r\nX-Test: value"} {
		in := RunRequest{BotID: "bot-001", Method: "GET", Path: "/go/ps/example/check", Confirm: true, ClientVersion: version}
		if _, err := run.Call(context.Background(), in); err == nil || !strings.Contains(err.Error(), "invalid client_version") {
			t.Fatalf("expected version validation error, got %v", err)
		}
	}
	if len(tokens) != 2 || len(run.Report().Steps) != 8 || strings.Contains(run.Report().Markdown(), "internal-token") {
		t.Fatal("invalid execution report or shared device")
	}
	for _, in := range []RunRequest{
		{BotID: "bot-001", Method: "GET", Path: "/profile/example/check"},
		{BotID: "bot-001", Method: "GET", Path: "/profile/../admin", Confirm: true},
		{BotID: "bot-001", Method: "GET", Path: "/profile-other/check", Confirm: true},
		{BotID: "bot-001", Method: "GET", Path: "/ps-devtools/mcp", Confirm: true},
		{BotID: "bot-001", Method: "GET", Path: "https://other.invalid/profile/check", Confirm: true},
	} {
		if _, err := run.Call(context.Background(), in); err == nil {
			t.Fatal("request should be refused")
		}
	}
	if calls != 8 {
		t.Fatal("rejected request hit transport")
	}
}

func TestDevRunRejectsUnsafeRouteRoots(t *testing.T) {
	for _, root := range []string{"", "/", "/ps-devtools/", "/ps-devtools/mcp/", "/mcp/", "/go/../profile/", "/profile/%2f/", "https://other.invalid/profile/"} {
		if _, err := NewDevRun(http.DefaultClient, "99", []string{"5550100001"}, fixtureCode, root); err == nil {
			t.Errorf("accepted invalid route root %q", root)
		}
	}
}

func TestDevRunRequiresValidConfiguredCode(t *testing.T) {
	for _, code := range []string{"", "12 34", "abcd"} {
		if _, err := NewDevRun(http.DefaultClient, "99", []string{"5550100001"}, code); err == nil {
			t.Fatal("accepted missing or malformed verification code")
		}
	}
}
