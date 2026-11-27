package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const devOrigin = "https://dev.partystar.cloud"

// NewDevRun requires operator-reserved, unused test numbers. Never generate
// numbers that may belong to real users or use this adapter outside 004.
func NewDevRun(client *http.Client, area string, numbers []string, code string, routeRoots ...string) (*Run, error) {
	if client == nil || !digits(area, 1, 4) {
		return nil, errors.New("invalid TestBot enrollment area or client")
	}
	if !digits(code, 4, 8) {
		return nil, errors.New("PS_MCP_TESTBOT_RUN_VERIFY_CODE must contain 4 to 8 digits")
	}
	if len(routeRoots) == 0 {
		routeRoots = []string{"/go/ps/"}
	}
	for _, root := range routeRoots {
		if !validAppRouteRoot(root) {
			return nil, errors.New("invalid TestBot App route prefix; expected a business path ending in /")
		}
	}
	for _, number := range numbers {
		if !digits(number, 6, 15) || number[0] == '0' {
			return nil, errors.New("invalid TestBot reserved number")
		}
	}
	isolated := *client
	isolated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	isolated.Jar = nil
	signer := &Service{config: Config{BaseURL: devOrigin, LoginQuery: map[string]string{"package": "sg.partying.lcb.ios", "v": "1", "_ipv": "0", "_platform": "ios", "_index": "43", "_model": "iPhone", "_abi": ""}}}
	adapter := &devEnrollment{client: &isolated, area: area, signer: signer}
	run, err := NewRun(numbers, code, adapter)
	if err == nil {
		run.client = &isolated
		run.signer = signer
		run.routeRoots = append([]string(nil), routeRoots...)
	}
	return run, err
}

func digits(value string, min, max int) bool {
	return len(value) >= min && len(value) <= max && strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) == -1
}

type devEnrollment struct {
	client *http.Client
	area   string
	signer *Service
}

func (a *devEnrollment) RequestCode(ctx context.Context, mobile, device string) error {
	_, err := a.post(ctx, "/account/sendVerifyCode", device, url.Values{"area": {a.area}, "mobile": {mobile}, "type": {"PhoneCodeType.register"}})
	return err
}

func (a *devEnrollment) RegisterAndLogin(ctx context.Context, mobile, device, code string) (Identity, error) {
	reply, err := a.post(ctx, "/account/login", device, url.Values{"area": {a.area}, "mobile": {mobile}, "code": {code}})
	return reply.Data, err
}

func (a *devEnrollment) post(ctx context.Context, path, device string, form url.Values) (reply struct {
	Success bool
	Data    Identity
}, err error) {
	// Use the same client profile and existing signer as the legacy TestBot.
	target, err := a.signer.buildURL(path, a.signer.legacySignedQuery(nil))
	if err != nil {
		return reply, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return reply, err
	}
	applyDevice(req, device)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.client.Do(req)
	if err != nil {
		return reply, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, defaultMaxResponseBytes)
	if err != nil {
		return reply, err
	}
	var payload struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.Unmarshal(raw, &payload) != nil || !payload.Success {
		return reply, errors.New("account endpoint rejected request")
	}
	if path == "/account/login" {
		var data struct {
			UID   uint64 `json:"uid"`
			Token string `json:"token"`
		}
		if err := json.Unmarshal(payload.Data, &data); err != nil {
			return reply, err
		}
		reply.Data = Identity{UID: data.UID, Token: data.Token}
	}
	return reply, nil
}

func applyDevice(req *http.Request, device string) {
	req.Header.Set("User-Agent", "Xs ios V3.8.0.0 / Js V1.0.0.0 / Login V1")
	req.Header.Set("User-Did", device)
	req.Header.Set("User-Tag", device)
	req.Header.Set("Accept", "application/json")
}
