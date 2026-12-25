package testbot

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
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
	registrationReady() bool
	setInitialPassword(context.Context, string, Identity) error
	verifyInitialPassword(context.Context, string, string) (Identity, error)
}
type MobileEnrollmentInput struct{ Mobile, Password, Mode string }
type MobileRun struct {
	*Run
	area         string
	reserved     []PreflightRange
	loginMobiles map[string]struct{}
	mobiles      map[string]bool
	labKey       []byte
	fixedKey     [32]byte
	labAccounts  map[string]labAccount
	labSessions  map[string]labSession
}

type labAccount struct {
	mobile string
	key    [32]byte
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
	return &MobileRun{Run: run, area: area, reserved: append([]PreflightRange(nil), reserved...), mobiles: make(map[string]bool), labAccounts: make(map[string]labAccount)}, nil
}

func labAccountIndex(secret []byte, area, mobile string) [32]byte {
	area = strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(area), "+"), "0")
	mobile = strings.TrimLeft(strings.TrimSpace(mobile), "0")
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("test-lab-account\x00" + area + "\x00" + mobile))
	var key [32]byte
	copy(key[:], mac.Sum(nil))
	return key
}

// ConfigureLab enables coordination for existing and Lab sessions.
func (r *MobileRun) ConfigureLab(store *testlab.Store, key []byte, fixedArea, fixedMobile string) error {
	r.labMu.Lock()
	defer r.labMu.Unlock()
	r.labRequired = true
	if store == nil || len(key) < 32 {
		return testlab.ErrUnavailable
	}
	if r.lab == store {
		return nil
	}
	if fixedArea != "" || fixedMobile != "" {
		area := strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(fixedArea), "+"), "0")
		mobile := strings.TrimLeft(strings.TrimSpace(fixedMobile), "0")
		if !digits(area, 1, 4) || !digits(mobile, 6, 15) {
			return testlab.ErrUnavailable
		}
		r.fixedKey = labAccountIndex(key, area, mobile)
	}
	r.lab = store
	r.labKey = append([]byte(nil), key...)
	r.labGenerations = make(map[string]uint64)
	r.labSessions = make(map[string]labSession)
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, account := range r.labAccounts {
		account.key = labAccountIndex(key, r.area, account.mobile)
		r.labAccounts[id] = account
	}
	return nil
}

func (r *MobileRun) ConfigureLabUnavailable() {
	r.labMu.Lock()
	defer r.labMu.Unlock()
	r.labRequired = true
}

func (r *MobileRun) ClearLabRequirement() {
	r.labMu.Lock()
	defer r.labMu.Unlock()
	r.labRequired = r.lab != nil
}

func (r *MobileRun) ConfigureLabQuota(store *testlab.Store) {
	r.labMu.Lock()
	defer r.labMu.Unlock()
	r.labQuota = store
}

func (r *MobileRun) LabSessionAuthorized(ctx context.Context, mobile string) bool {
	if !digits(mobile, 6, 15) || mobile[0] == '0' {
		return false
	}
	_, exact := r.loginMobiles[mobile]
	return exact || containsPreflightRange(activePreflightRanges(ctx, r.reserved), mobile)
}

func (r *MobileRun) AuthorizeLabLogin(ctx context.Context, mobile string) ([32]byte, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	return r.authorizeLabLogin(ctx, mobile)
}

func (r *MobileRun) authorizeLabLogin(ctx context.Context, mobile string) ([32]byte, error) {
	if !r.lab.Accepting() {
		return [32]byte{}, testlab.ErrUnavailable
	}
	if !r.LabSessionAuthorized(ctx, mobile) {
		return [32]byte{}, testlab.ErrSession
	}
	key := labAccountIndex(r.labKey, r.area, mobile)
	if key == r.fixedKey {
		return [32]byte{}, testlab.ErrBotConflict
	}
	return key, nil
}

// RegisterLabBot only accepts a successfully verified mobile enrollment.
func (r *MobileRun) RegisterLabBot(ctx context.Context, botID string, in testlab.EditBotInput) (testlab.Bot, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	if !r.lab.Accepting() {
		return testlab.Bot{}, testlab.ErrUnavailable
	}
	r.mu.Lock()
	account, ok := r.labAccounts[botID]
	identity := r.identities[botID]
	generation := r.labGenerations[botID]
	r.mu.Unlock()
	if !ok || identity.UID == 0 || !r.LabSessionAuthorized(ctx, account.mobile) {
		return testlab.Bot{}, testlab.ErrSession
	}
	if account.key == r.fixedKey {
		return testlab.Bot{}, testlab.ErrBotConflict
	}
	return r.lab.RegisterBot(ctx, identity.UID, account.key, generation, in)
}

func (r *MobileRun) legacySessionAuthorized(ctx context.Context, botID string) bool {
	if r.lab == nil {
		return true
	}
	r.mu.Lock()
	account, ok := r.labAccounts[botID]
	r.mu.Unlock()
	return ok && r.LabSessionAuthorized(ctx, account.mobile)
}

// ConfigureLoginMobiles loads exact additional login accounts at startup, before serving requests.
func (r *MobileRun) ConfigureLoginMobiles(raw string) error {
	if raw == "" {
		return nil
	}
	var mobiles []string
	if json.Unmarshal([]byte(raw), &mobiles) != nil || mobiles == nil {
		return errors.New("TestBot login mobiles must be a JSON array of phone number strings")
	}
	allowed := make(map[string]struct{}, len(mobiles))
	for _, mobile := range mobiles {
		if !digits(mobile, 6, 15) || mobile[0] == '0' {
			return errors.New("invalid number in TestBot login mobiles")
		}
		allowed[mobile] = struct{}{}
	}
	r.loginMobiles = allowed
	return nil
}

func (r *MobileRun) EnrollMobile(ctx context.Context, in MobileEnrollmentInput) (RunBot, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	if !digits(in.Mobile, 6, 15) || in.Mobile[0] == '0' {
		return RunBot{}, errors.New("invalid TestBot mobile number")
	}
	mode := in.Mode
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "register" && mode != "login" {
		return RunBot{}, errors.New("invalid TestBot enrollment mode")
	}
	if !containsPreflightRange(activePreflightRanges(ctx, r.reserved), in.Mobile) {
		if mode == "register" {
			return RunBot{}, errors.New("mobile is not reserved for TestBot registration")
		}
		if _, ok := r.loginMobiles[in.Mobile]; !ok {
			return RunBot{}, errors.New("mobile is not authorized for TestBot login")
		}
		mode = "login" // Never look up or register a number outside the reserved range.
	}
	if mode == "login" && in.Password == "" {
		return RunBot{}, errors.New("password is required")
	}
	if err := ctx.Err(); err != nil {
		return RunBot{}, err
	}
	var accountKey [32]byte
	if r.labRequired {
		if r.lab == nil {
			return RunBot{}, testlab.ErrUnavailable
		}
		accountKey = labAccountIndex(r.labKey, r.area, in.Mobile)
		done, err := r.lab.BeginLegacyLogin(ctx, accountKey)
		if err != nil {
			return RunBot{}, err
		}
		defer done()
	}
	adapter := r.adapter.(mobileEnrollmentAdapter)
	// Reserve the number before lookup so concurrent calls cannot both send SMS.
	r.mu.Lock()
	if r.lab != nil && mode == "login" && r.mobiles[in.Mobile] {
		r.forgetRevokedSession(in.Mobile)
	}
	if r.mobiles[in.Mobile] {
		r.mu.Unlock()
		return RunBot{}, errors.New("mobile is already used by this run")
	}
	r.mobiles[in.Mobile] = true
	r.mu.Unlock()
	keepReservation := false
	defer func() {
		if !keepReservation {
			r.mu.Lock()
			delete(r.mobiles, in.Mobile)
			r.mu.Unlock()
		}
	}()
	register := false
	if mode != "login" {
		status, err := adapter.Lookup(ctx, in.Mobile)
		if err != nil || (status != "candidate" && status != "exists") {
			return RunBot{}, errors.New("could not determine mobile account state")
		}
		if mode == "register" && status != "candidate" {
			return RunBot{}, errors.New("mobile is already registered")
		}
		register = status == "candidate"
	}
	if !register && in.Password == "" {
		return RunBot{}, errors.New("password is required")
	}
	if register && !adapter.registrationReady() {
		return RunBot{}, errors.New("TestBot registration password is not configured")
	}
	device := newRequestID()
	r.mu.Lock()
	r.next++
	botID := fmt.Sprintf("bot-%03d", r.next)
	r.mu.Unlock()
	var identity Identity
	var err error
	started := time.Now().UTC()
	stage := "password_login"
	if register {
		keepReservation = true // Never automatically retry an attempted registration.
		if err := r.adapter.RequestCode(ctx, in.Mobile, device); err != nil {
			r.record(botID, "request_code", "failed", started)
			return RunBot{}, errors.New("verification-code request failed")
		}
		r.record(botID, "request_code", "passed", started)
		started = time.Now().UTC()
		stage = "go_register"
		identity, err = r.adapter.RegisterAndLogin(ctx, in.Mobile, device, r.code)
	} else {
		identity, err = adapter.LoginWithPassword(ctx, in.Mobile, device, in.Password)
	}
	if err != nil || identity.UID == 0 || identity.Token == "" {
		r.record(botID, stage, "failed", started)
		return RunBot{}, errors.New("registration/login failed")
	}
	var generation uint64
	if r.lab != nil {
		generation, err = r.lab.LegacyLoginGeneration(ctx, identity.UID, accountKey)
		if err != nil {
			r.record(botID, stage, "failed", started)
			return RunBot{}, err
		}
	}
	r.mu.Lock()
	if r.uids[identity.UID] {
		r.appendStep(botID, stage, "failed", started)
		r.mu.Unlock()
		return RunBot{}, errors.New("mobile account is already used by this run")
	}
	bot := RunBot{ID: botID, UID: identity.UID}
	r.uids[identity.UID] = true
	keepReservation = true
	r.report.Bots = append(r.report.Bots, bot)
	r.appendStep(botID, stage, "passed", started)
	r.mu.Unlock()
	if register {
		started = time.Now().UTC()
		if err := adapter.setInitialPassword(ctx, device, identity); err != nil {
			r.record(botID, "set_password", "failed", started)
			return RunBot{}, fmt.Errorf("Go registration succeeded for UID %d; first password was not confirmed (see TestBot report)", bot.UID)
		}
		r.record(botID, "set_password", "passed", started)
		started = time.Now().UTC()
		verified, err := adapter.verifyInitialPassword(ctx, in.Mobile, device)
		if err != nil || verified.UID != identity.UID || verified.Token == "" {
			r.record(botID, "verify_password_login", "failed", started)
			return RunBot{}, fmt.Errorf("Go registration succeeded for UID %d; password login was not verified (see TestBot report)", bot.UID)
		}
		r.record(botID, "verify_password_login", "passed", started)
		identity = verified
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.identities[botID] = identity
	r.devices[botID] = device
	r.labAccounts[botID] = labAccount{mobile: in.Mobile, key: accountKey}
	if r.lab != nil {
		r.labGenerations[botID] = generation
	}
	return bot, nil
}

// The caller holds the session and Lab login locks.
func (r *MobileRun) forgetRevokedSession(mobile string) {
	for id, account := range r.labAccounts {
		if account.mobile != mobile {
			continue
		}
		uid := r.identities[id].UID
		if r.lab.LegacyLoginSessionCurrent(uid, r.labGenerations[id]) {
			return
		}
		delete(r.uids, uid)
		delete(r.identities, id)
		delete(r.devices, id)
		delete(r.labGenerations, id)
		delete(r.labAccounts, id)
		delete(r.mobiles, mobile)
		return
	}
}
func containsPreflightRange(ranges []PreflightRange, mobile string) bool {
	for _, r := range ranges {
		if r.Contains(mobile) {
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
	mu             sync.Mutex
	fixtures       []string
	next           int
	code           string
	adapter        enrollmentAdapter
	client         *http.Client
	routeRoots     []string
	signer         *Service
	devices        map[string]string
	requests       int
	identities     map[string]Identity
	uids           map[uint64]bool
	report         RunReport
	labMu          sync.RWMutex
	labQuota       *testlab.Store
	lab            *testlab.Store
	labRequired    bool
	labGenerations map[string]uint64
}

func (r *Run) beginLegacyApp(ctx context.Context, uid, generation uint64) (func(), error) {
	if !r.labRequired {
		return func() {}, nil
	}
	if r.lab == nil {
		return nil, testlab.ErrUnavailable
	}
	return r.lab.BeginLegacyApp(ctx, uid, generation)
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
