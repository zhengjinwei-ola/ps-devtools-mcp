package testbot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Identity is returned by the enrollment adapter; its token is never a report field.
type Identity struct {
	UID   uint64 `json:"uid"`
	Token string `json:"-"`
}

type enrollmentAdapter interface {
	RequestCode(context.Context, string, string) error
	RegisterAndLogin(context.Context, string, string, string) (Identity, error)
}

type mobileEnrollmentAdapter interface {
	enrollmentAdapter
	LoginWithPassword(context.Context, string, string, string) (Identity, error)
	Lookup(context.Context, string) (string, error)
}
type MobileEnrollmentInput struct{ Mobile, Password, Mode string }
type MobileRun struct {
	*Run
	reserved []PreflightRange
	mobiles  map[string]bool
}

func NewMobileRun(adapter mobileEnrollmentAdapter, area string, reserved []PreflightRange, code string) (*MobileRun, error) {
	if !digits(area, 1, 4) || !digits(code, 4, 8) || adapter == nil {
		return nil, errors.New("invalid TestBot mobile enrollment configuration")
	}
	if err := validatePreflightRanges(reserved); err != nil {
		return nil, err
	}
	run, err := NewRun([]string{"mobile-enrollment"}, code, adapter)
	if err != nil {
		return nil, err
	}
	run.fixtures = nil
	return &MobileRun{Run: run, reserved: append([]PreflightRange(nil), reserved...), mobiles: make(map[string]bool)}, nil
}
func (r *MobileRun) EnrollMobile(ctx context.Context, in MobileEnrollmentInput) (RunBot, error) {
	if !digits(in.Mobile, 6, 15) || in.Mobile[0] == '0' || !containsPreflightRange(r.reserved, in.Mobile) {
		return RunBot{}, errors.New("mobile is not reserved for TestBot")
	}
	mode := in.Mode
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "register" && mode != "login" {
		return RunBot{}, errors.New("invalid TestBot enrollment mode")
	}
	status, err := r.adapter.(mobileEnrollmentAdapter).Lookup(ctx, in.Mobile)
	if err != nil || (status != "candidate" && status != "exists") {
		return RunBot{}, errors.New("could not determine mobile account state")
	}
	if mode == "register" && status != "candidate" {
		return RunBot{}, errors.New("mobile is already registered")
	}
	if mode == "login" && status != "exists" {
		return RunBot{}, errors.New("mobile is not registered")
	}
	if (mode == "login" || (mode == "auto" && status == "exists")) && in.Password == "" {
		return RunBot{}, errors.New("password is required")
	}
	device := newRequestID()
	r.mu.Lock()
	r.next++
	botID := fmt.Sprintf("bot-%03d", r.next)
	r.mu.Unlock()
	var identity Identity
	if mode == "register" || (mode == "auto" && status == "candidate") {
		if err := r.adapter.RequestCode(ctx, in.Mobile, device); err != nil {
			return RunBot{}, errors.New("verification-code request failed")
		}
		identity, err = r.adapter.RegisterAndLogin(ctx, in.Mobile, device, r.code)
	} else {
		identity, err = r.adapter.(mobileEnrollmentAdapter).LoginWithPassword(ctx, in.Mobile, device, in.Password)
	}
	if err != nil || identity.UID == 0 || identity.Token == "" {
		return RunBot{}, errors.New("registration/login failed")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mobiles[in.Mobile] {
		return RunBot{}, errors.New("mobile is already used by this run")
	}
	if r.uids[identity.UID] {
		return RunBot{}, errors.New("mobile account is already used by this run")
	}
	r.uids[identity.UID] = true
	r.mobiles[in.Mobile] = true
	r.identities[botID] = identity
	r.devices[botID] = device
	r.report.Bots = append(r.report.Bots, RunBot{ID: botID, UID: identity.UID})
	return RunBot{ID: botID, UID: identity.UID}, nil
}
func containsPreflightRange(ranges []PreflightRange, mobile string) bool {
	for _, r := range ranges {
		if r.contains(mobile) {
			return true
		}
	}
	return false
}

type RunBot struct {
	ID  string `json:"bot_id"`
	UID uint64 `json:"uid"`
}

type RunStep struct {
	BotID      string    `json:"bot_id"`
	Stage      string    `json:"stage"`
	Outcome    string    `json:"outcome"`
	StartedAt  time.Time `json:"started_at"`
	ElapsedMS  int64     `json:"elapsed_ms"`
	RequestID  string    `json:"request_id,omitempty"`
	HTTPStatus int       `json:"http_status,omitempty"`
}

type RunReport struct {
	ID        string    `json:"run_id"`
	StartedAt time.Time `json:"started_at"`
	Bots      []RunBot  `json:"bots"`
	Steps     []RunStep `json:"steps"`
}

func (r RunReport) Markdown() string {
	var out strings.Builder
	fmt.Fprintf(&out, "# TestBot %s\n\n开始：%s\n\n## 参与账号\n\n", r.ID, r.StartedAt.Format(time.RFC3339))
	for _, bot := range r.Bots {
		fmt.Fprintf(&out, "- %s：UID %d\n", bot.ID, bot.UID)
	}
	out.WriteString("\n## 执行记录\n\n| Bot | 步骤 | 结果 | 开始 (UTC) | 耗时 (ms) | HTTP | 请求 ID |\n|---|---|---|---|---:|---:|---|\n")
	for _, step := range r.Steps {
		fmt.Fprintf(&out, "| %s | %s | %s | %s | %d | %d | %s |\n", step.BotID, step.Stage, step.Outcome, step.StartedAt.Format(time.RFC3339), step.ElapsedMS, step.HTTPStatus, step.RequestID)
	}
	out.WriteString("\n未验证清理；本报告不代表业务状态已核验。\n")
	return out.String()
}

// Run consumes only operator-provisioned fixtures. A failed or ambiguous
// enrollment consumes its fixture too: a timeout does not prove no user exists.
type Run struct {
	mu         sync.Mutex
	fixtures   []string
	next       int
	code       string
	adapter    enrollmentAdapter
	client     *http.Client
	routeRoots []string
	signer     *Service
	devices    map[string]string
	requests   int
	identities map[string]Identity
	uids       map[uint64]bool
	report     RunReport
}

func NewRun(fixtures []string, code string, adapter enrollmentAdapter) (*Run, error) {
	if len(fixtures) == 0 || len(fixtures) > 16 || code == "" || adapter == nil {
		return nil, errors.New("enrollment requires 1–16 reserved fixtures, a test code and an adapter")
	}
	seen := make(map[string]bool, len(fixtures))
	for _, fixture := range fixtures {
		if strings.TrimSpace(fixture) != fixture || fixture == "" || seen[fixture] {
			return nil, errors.New("enrollment fixtures must be nonempty and unique")
		}
		seen[fixture] = true
	}
	return &Run{fixtures: append([]string(nil), fixtures...), code: code, adapter: adapter, identities: make(map[string]Identity), devices: make(map[string]string), uids: make(map[uint64]bool), report: RunReport{ID: newRequestID(), StartedAt: time.Now().UTC(), Bots: []RunBot{}, Steps: []RunStep{}}}, nil
}

func (r *Run) Enroll(ctx context.Context) (RunBot, error) {
	if err := ctx.Err(); err != nil {
		return RunBot{}, err
	}
	r.mu.Lock()
	if r.next >= len(r.fixtures) {
		r.mu.Unlock()
		return RunBot{}, errors.New("no unused enrollment fixtures")
	}
	fixture := r.fixtures[r.next]
	r.next++
	botID := fmt.Sprintf("bot-%03d", r.next)
	r.mu.Unlock()
	device := newRequestID()
	started := time.Now().UTC()
	if err := r.adapter.RequestCode(ctx, fixture, device); err != nil {
		r.record(botID, "request_code", "failed", started)
		return RunBot{}, errors.New("verification-code request failed")
	}
	r.record(botID, "request_code", "passed", started)
	started = time.Now().UTC()
	if ctx.Err() != nil {
		r.record(botID, "register_and_login", "skipped", started)
		return RunBot{}, ctx.Err()
	}
	identity, err := r.adapter.RegisterAndLogin(ctx, fixture, device, r.code)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil || identity.UID == 0 || identity.Token == "" || r.uids[identity.UID] {
		r.appendStep(botID, "register_and_login", "failed", started)
		return RunBot{}, errors.New("registration/login did not produce a distinct authenticated identity")
	}
	bot := RunBot{ID: botID, UID: identity.UID}
	r.uids[identity.UID] = true
	r.identities[botID] = identity
	r.devices[botID] = device
	r.report.Bots = append(r.report.Bots, bot)
	r.appendStep(botID, "register_and_login", "passed", started)
	return bot, nil
}

func (r *Run) record(botID, stage, outcome string, started time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendStep(botID, stage, outcome, started)
}

func (r *Run) appendStep(botID, stage, outcome string, started time.Time) {
	r.report.Steps = append(r.report.Steps, RunStep{BotID: botID, Stage: stage, Outcome: outcome, StartedAt: started, ElapsedMS: time.Since(started).Milliseconds()})
}

func (r *Run) Report() RunReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	report := r.report
	report.Bots = append([]RunBot{}, report.Bots...)
	report.Steps = append([]RunStep{}, report.Steps...)
	return report
}
