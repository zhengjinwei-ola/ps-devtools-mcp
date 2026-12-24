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
	adapter := newDevAccountClient(client, area)
	run, err := NewRun(numbers, code, adapter)
	if err == nil {
		run.client = adapter.client
		run.signer = adapter.signer
		run.routeRoots = append([]string(nil), routeRoots...)
	}
	return run, err
}

func NewDevMobileRun(client *http.Client, area string, ranges []PreflightRange, code, registrationPassword string, routeRoots ...string) (*MobileRun, error) {
	if client == nil || !digits(area, 1, 4) || !digits(code, 4, 8) {
		return nil, errors.New("invalid TestBot mobile enrollment configuration")
	}
	if len(routeRoots) == 0 {
		routeRoots = []string{"/go/ps/"}
	}
	for _, root := range routeRoots {
		if !validAppRouteRoot(root) {
			return nil, errors.New("invalid TestBot App route prefix; expected a business path ending in /")
		}
	}
	adapter := newDevAccountClient(client, area)
	run, err := NewMobileRun(&devMobileEnrollment{devEnrollment: adapter, registrationPassword: registrationPassword}, area, ranges, code)
	if err == nil {
		run.client = adapter.client
		run.signer = adapter.signer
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

func newDevAccountClient(client *http.Client, area string) *devEnrollment {
	isolated := *client
	isolated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	isolated.Jar = nil
	signer := &Service{config: Config{BaseURL: devOrigin, LoginQuery: map[string]string{"package": "sg.partying.lcb.ios", "v": "1", "_ipv": "0", "_platform": "ios", "_index": "43", "_model": "iPhone", "_abi": ""}}}
	return &devEnrollment{client: &isolated, area: area, signer: signer}
}

func (a *devEnrollment) Lookup(ctx context.Context, mobile string) (string, error) {
	raw, err := a.post(ctx, "/account/mobileExist", newRequestID(), map[string]string{"format": "json"}, url.Values{"area": {a.area}, "mobile": {mobile}})
	if err != nil {
		return "", err
	}
	var data struct {
		Exist       *bool `json:"exist"`
		AllowSignup *bool `json:"allow_sign_up"`
	}
	if json.Unmarshal(raw, &data) != nil || data.Exist == nil || data.AllowSignup == nil {
		return "", errors.New("invalid account state")
	}
	if *data.Exist {
		return "exists", nil
	}
	if *data.AllowSignup {
		return "candidate", nil
	}
	return "unknown", nil
}

func (a *devEnrollment) LoginWithPassword(ctx context.Context, mobile, device, password string) (Identity, error) {
	raw, err := a.post(ctx, "/account/passwordLogin", device, nil, url.Values{"area": {a.area}, "mobile": {mobile}, "password": {sha1Hex(password)}})
	if err != nil {
		return Identity{}, err
	}
	var data struct {
		UID   uint64 `json:"uid"`
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &data) != nil || data.UID == 0 || data.Token == "" {
		return Identity{}, errors.New("invalid login response")
	}
	return Identity{UID: data.UID, Token: data.Token}, nil
}
func (a *devEnrollment) RequestCode(ctx context.Context, mobile, device string) error {
	_, err := a.post(ctx, "/account/sendVerifyCode", device, nil, url.Values{"area": {a.area}, "mobile": {mobile}, "type": {"PhoneCodeType.register"}})
	return err
}

func (a *devEnrollment) RegisterAndLogin(ctx context.Context, mobile, device, code string) (Identity, error) {
	raw, err := a.post(ctx, "/account/login", device, nil, url.Values{"area": {a.area}, "mobile": {mobile}, "code": {code}})
	if err != nil {
		return Identity{}, err
	}
	var data struct {
		UID   uint64 `json:"uid"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return Identity{}, err
	}
	return Identity{UID: data.UID, Token: data.Token}, nil
}

type devMobileEnrollment struct {
	*devEnrollment
	registrationPassword string
}

func (a *devMobileEnrollment) registrationReady() bool {
	return strings.TrimSpace(a.registrationPassword) != ""
}

func (a *devMobileEnrollment) RegisterAndLogin(ctx context.Context, mobile, device, code string) (Identity, error) {
	raw, err := a.post(ctx, "/go/ps/account/mobileRegister", device, map[string]string{"format": "json"}, url.Values{"area": {a.area}, "mobile": {mobile}, "code": {code}})
	if err != nil {
		return Identity{}, err
	}
	var data struct {
		UID   uint64 `json:"uid"`
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &data) != nil || data.UID == 0 || data.Token == "" {
		return Identity{}, errors.New("invalid registration response")
	}
	return Identity{UID: data.UID, Token: data.Token}, nil
}

func (a *devMobileEnrollment) setInitialPassword(ctx context.Context, device string, identity Identity) error {
	password := sha1Hex(a.registrationPassword)
	_, err := a.postWithToken(ctx, "/account/setPassword", device, identity.Token, nil, url.Values{"password": {password}, "password2": {password}})
	return err
}

func (a *devMobileEnrollment) verifyInitialPassword(ctx context.Context, mobile, device string) (Identity, error) {
	return a.LoginWithPassword(ctx, mobile, device, a.registrationPassword)
}

func (a *devEnrollment) post(ctx context.Context, path, device string, query map[string]string, form url.Values) (json.RawMessage, error) {
	return a.postWithToken(ctx, path, device, "", query, form)
}

func (a *devEnrollment) postWithToken(ctx context.Context, path, device, token string, query map[string]string, form url.Values) (json.RawMessage, error) {
	// Use the same client profile and existing signer as the legacy TestBot.
	target, err := a.signer.buildURL(path, a.signer.legacySignedQuery(query))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	applyDevice(req, device, defaultNativeVersion)
	if id, ok := ctx.Value(labLoginRequestKey{}).(string); ok {
		req.Header.Set("X-TestBot-Request-ID", id)
	}
	if token != "" {
		req.Header.Set("User-Token", token)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, defaultMaxResponseBytes)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.Unmarshal(raw, &payload) != nil || !payload.Success {
		return nil, errors.New("account endpoint rejected request")
	}
	return payload.Data, nil
}

const defaultNativeVersion = "3.8.0.0"

func applyDevice(req *http.Request, device, version string) {
	req.Header.Set("User-Agent", "Xs ios V"+version+" / Js V1.0.0.0 / Login V1")
	req.Header.Set("User-Did", device)
	req.Header.Set("User-Tag", device)
	req.Header.Set("User-Language", "zh_cn")
	req.Header.Set("Accept", "application/json")
}
