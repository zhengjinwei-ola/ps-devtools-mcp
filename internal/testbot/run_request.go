package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/redact"
)

var clientRoute = regexp.MustCompile(`^/[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)
var clientVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})(\.(0|[1-9][0-9]{0,2})){3}$`)

func validClientVersion(version string) bool {
	if !clientVersionPattern.MatchString(version) {
		return false
	}
	for _, part := range strings.Split(version, ".") {
		if _, err := strconv.ParseUint(part, 10, 8); err != nil {
			return false
		}
	}
	return true
}

func validAppRouteRoot(root string) bool {
	if len(root) >= 256 || !strings.HasSuffix(root, "/") || !clientRoute.MatchString(strings.TrimSuffix(root, "/")) {
		return false
	}
	root = strings.ToLower(root)
	for _, reserved := range []string{"/ps-devtools/", "/mcp/", "/admin/", "/actuator/", "/debug/", "/internal/", "/gk/v1/external/"} {
		if strings.HasPrefix(root, reserved) || strings.HasPrefix(reserved, root) {
			return false
		}
	}
	return true
}

func (r *Run) allowsAppPath(path string) bool {
	if len(path) > 256 || !clientRoute.MatchString(path) {
		return false
	}
	for _, root := range r.routeRoots {
		if strings.HasPrefix(path, root) {
			return true
		}
	}
	return false
}

type RunRequest struct {
	BotID         string            `json:"bot_id"`
	Method        string            `json:"method"`
	Path          string            `json:"path"`
	Query         map[string]string `json:"query,omitempty"`
	JSON          string            `json:"json_body,omitempty"`
	Form          map[string]string `json:"form,omitempty"`
	Confirm       bool              `json:"confirm_side_effect"`
	ClientVersion string            `json:"client_version,omitempty" jsonschema:"App version for this request only, e.g. 3.14.0.0; defaults to 3.8.0.0"`
}

func (r *Run) Call(ctx context.Context, in RunRequest) (CallOutput, error) {
	if r.client == nil || !r.allowsAppPath(in.Path) {
		return CallOutput{}, errors.New("expected a path under a configured test App route prefix")
	}
	if !in.Confirm {
		return CallOutput{}, errors.New("confirm_side_effect is required for unclassified App requests")
	}
	if in.Method != http.MethodGet && in.Method != http.MethodPost {
		return CallOutput{}, errors.New("expected GET or POST")
	}
	version := in.ClientVersion
	if version == "" {
		version = defaultNativeVersion
	} else if !validClientVersion(version) {
		return CallOutput{}, errors.New("invalid client_version: expected four decimal components from 0 to 255 without leading zeros")
	}
	if (in.JSON != "" && (in.Form != nil || !json.Valid([]byte(in.JSON)))) || (in.Method == http.MethodGet && (in.JSON != "" || in.Form != nil)) {
		return CallOutput{}, errors.New("invalid request body")
	}
	for key := range in.Query {
		if strings.HasPrefix(key, "_") || key == "package" || key == "v" {
			return CallOutput{}, errors.New("client query fields are server-managed")
		}
	}
	body, media := in.JSON, "application/json"
	if in.Form != nil {
		values := url.Values{}
		for key, value := range in.Form {
			values.Set(key, value)
		}
		body, media = values.Encode(), "application/x-www-form-urlencoded"
	}
	if len(body) > maxRequestBodyBytes {
		return CallOutput{}, errors.New("request body too large")
	}
	r.mu.Lock()
	identity, ok := r.identities[in.BotID]
	device := r.devices[in.BotID]
	if !ok || r.requests >= 64 {
		r.mu.Unlock()
		return CallOutput{}, errors.New("unknown Bot or run request limit reached")
	}
	r.requests++
	r.mu.Unlock()
	target, err := r.signer.buildURL(in.Path, r.signer.legacySignedQuery(in.Query))
	if err != nil || len(target) > 8192 {
		return CallOutput{}, errors.New("invalid query or query too large")
	}
	req, err := http.NewRequestWithContext(ctx, in.Method, target, strings.NewReader(body))
	if err != nil {
		return CallOutput{}, errors.New("invalid App request")
	}
	applyDevice(req, device, version)
	req.Header.Set("User-Token", identity.Token)
	if body != "" {
		req.Header.Set("Content-Type", media)
	}
	id := newRequestID()
	req.Header.Set("X-TestBot-Request-ID", id)
	start := time.Now().UTC()
	step := RunStep{BotID: in.BotID, Stage: in.Method + " " + in.Path, StartedAt: start, Outcome: "transport_failed", RequestID: id}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		step.ElapsedMS = time.Since(start).Milliseconds()
		r.report.Steps = append(r.report.Steps, step)
	}()
	resp, err := r.client.Do(req)
	if err != nil {
		return CallOutput{}, errors.New("App request did not return a response; state may have changed")
	}
	defer resp.Body.Close()
	step.HTTPStatus = resp.StatusCode
	raw, truncated, err := readLimitedWithTruncation(resp.Body, defaultMaxResponseBytes)
	if err != nil {
		return CallOutput{}, errors.New("could not read App response")
	}
	step.Outcome = "http_received"
	if resp.StatusCode >= 400 {
		step.Outcome = "http_error"
	}
	media = resp.Header.Get("Content-Type")
	// Suppress a response that echoes the current credential by value as well as key.
	var result any = "[REDACTED]"
	if !strings.Contains(string(raw), identity.Token) {
		result = redact.Response(raw, media, truncated)
	}
	return CallOutput{Endpoint: in.Path, RequestID: id, StatusCode: resp.StatusCode, ContentType: media, Body: result, ElapsedMS: time.Since(start).Milliseconds(), Truncated: truncated}, nil
}
