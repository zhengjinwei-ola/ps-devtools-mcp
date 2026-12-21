package testbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

const maxPreflightCandidates = 16

type CandidatePreflightInput struct {
	Area    string   `json:"area" jsonschema:"Reserved dialing area (1 to 4 ASCII digits)"`
	Numbers []string `json:"numbers" jsonschema:"1 to 16 unique operator-reserved test phone numbers in the given area"`
}

type CandidatePreflightOutput struct {
	Candidates []CandidateStatus `json:"candidates"`
}

type CandidateStatus struct {
	Index  int    `json:"index" jsonschema:"One-based position in the input list"`
	Status string `json:"status" jsonschema:"candidate, exists, signup_disallowed, or unknown"`
}

// DevPreflight is a read-only lookup scoped to operator-reserved 004 fixtures.
type DevPreflight struct {
	account  *devEnrollment
	reserved []PreflightRange
}

func NewDevPreflight(client *http.Client, area string, reserved []PreflightRange) (*DevPreflight, error) {
	if client == nil || !digits(area, 1, 4) {
		return nil, errors.New("TestBot preflight requires a client and valid area")
	}
	if err := validatePreflightRanges(reserved); err != nil {
		return nil, err
	}
	return &DevPreflight{account: newDevAccountClient(client, area), reserved: slices.Clone(reserved)}, nil
}

func (p *DevPreflight) Check(ctx context.Context, in CandidatePreflightInput) (CandidatePreflightOutput, error) {
	if len(in.Numbers) == 0 || len(in.Numbers) > maxPreflightCandidates {
		return CandidatePreflightOutput{}, fmt.Errorf("TestBot preflight requires 1 to %d candidates", maxPreflightCandidates)
	}
	if !digits(in.Area, 1, 4) {
		return CandidatePreflightOutput{}, errors.New("invalid TestBot preflight area")
	}
	if in.Area != p.account.area {
		return CandidatePreflightOutput{}, errors.New("area is not reserved for TestBot preflight")
	}
	// Check the whole batch before sending anything: the upstream logs lookup inputs.
	reserved := activePreflightRanges(ctx, p.reserved)
	seen := make(map[string]bool, len(in.Numbers))
	for i, number := range in.Numbers {
		if !digits(number, 6, 15) || number[0] == '0' {
			return CandidatePreflightOutput{}, fmt.Errorf("candidate %d has invalid phone format", i+1)
		}
		if seen[number] {
			return CandidatePreflightOutput{}, fmt.Errorf("candidate %d is a duplicate", i+1)
		}
		if !containsPreflightRange(reserved, number) {
			return CandidatePreflightOutput{}, fmt.Errorf("candidate %d is not reserved for TestBot preflight", i+1)
		}
		seen[number] = true
	}

	out := CandidatePreflightOutput{Candidates: make([]CandidateStatus, 0, len(in.Numbers))}
	for i, number := range in.Numbers {
		status := "unknown"
		if ctx.Err() == nil {
			status = p.lookup(ctx, number)
		}
		out.Candidates = append(out.Candidates, CandidateStatus{Index: i + 1, Status: status})
	}
	return out, nil
}

func activePreflightRanges(ctx context.Context, fallback []PreflightRange) []PreflightRange {
	if ranges := runtimeconfig.FromContext(ctx).TestBotRanges; ranges != nil {
		return ranges
	}
	return fallback
}

func (p *DevPreflight) lookup(ctx context.Context, number string) string {
	raw, err := p.account.post(ctx, "/account/mobileExist", newRequestID(), map[string]string{"format": "json"}, url.Values{"area": {p.account.area}, "mobile": {number}})
	var data struct {
		Exist       *bool `json:"exist"`
		AllowSignup *bool `json:"allow_sign_up"`
	}
	if err != nil || json.Unmarshal(raw, &data) != nil || data.Exist == nil || data.AllowSignup == nil {
		return "unknown"
	}
	if *data.Exist {
		return "exists"
	}
	if !*data.AllowSignup {
		return "signup_disallowed"
	}
	return "candidate"
}
