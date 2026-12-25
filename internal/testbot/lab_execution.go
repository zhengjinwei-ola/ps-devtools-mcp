package testbot

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type labSession struct {
	runID, mobile, device string
	identity              Identity
	seq                   int
}

type labAppLedger interface {
	LookupStep(context.Context, string, string, string, string) (testlab.Step, bool, error)
	BeginStep(context.Context, testlab.StepInput) (testlab.Step, bool, error)
	labStepCompletion
}

type labStepCompletion interface {
	CompleteStep(context.Context, string, int, string, testlab.Evidence, time.Duration) error
}

func (r *MobileRun) fingerprint(data any) string {
	encoded, _ := json.Marshal(data)
	hash := hmac.New(sha256.New, r.labKey)
	hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}

// EnrollLab authenticates an existing account on a new device for this run.
func (r *MobileRun) EnrollLab(ctx context.Context, in MobileEnrollmentInput, runID, opID string, expectedUID uint64) (RunBot, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	if in.Mode != "login" || in.Password == "" || expectedUID == 0 {
		return RunBot{}, testlab.ErrInvalid
	}
	key, err := r.authorizeLabLogin(ctx, in.Mobile)
	if err != nil {
		return RunBot{}, err
	}
	uid := strconv.FormatUint(expectedUID, 10)
	fingerprint := r.fingerprint(struct {
		Input MobileEnrollmentInput
		UID   string
	}{in, uid})
	step, recorded, err := r.lab.LookupStep(ctx, runID, opID, "login", fingerprint)
	if err != nil {
		return RunBot{}, err
	}
	if recorded {
		return r.recordedLabLogin(runID, step.Seq, expectedUID)
	}
	if err := r.lab.CheckLabAccount(ctx, expectedUID, runID, key); err != nil {
		return RunBot{}, err
	}
	device, id := newRequestID(), newRequestID()
	evidence := testlab.Evidence{Stage: "password_login", RequestID: id}
	step, recorded, err = r.lab.BeginStep(ctx, testlab.StepInput{RunID: runID, OpID: opID, UID: uid, Kind: "login", Fingerprint: fingerprint, Evidence: evidence})
	if err != nil {
		return RunBot{}, err
	}
	if recorded {
		return r.recordedLabLogin(runID, step.Seq, expectedUID)
	}
	started := time.Now()
	ctx = context.WithValue(ctx, labLoginRequestKey{}, id)
	identity, loginErr := r.adapter.(mobileEnrollmentAdapter).LoginWithPassword(ctx, in.Mobile, device, in.Password)
	var resultErr error
	outcome := "passed"
	switch {
	case loginErr != nil || identity.UID == 0 || identity.Token == "":
		outcome, evidence.ReasonCode, resultErr = "unknown", "login_unconfirmed", testlab.ErrBlocked
	case identity.UID != expectedUID:
		outcome, evidence.ReasonCode, resultErr = "unknown", "uid_mismatch", testlab.ErrUIDMismatch
	}
	if err := finishLabStep(ctx, r.lab, runID, step.Seq, outcome, evidence, started); err != nil {
		return RunBot{}, err
	}
	if resultErr != nil {
		return RunBot{}, resultErr
	}
	botID := labBotID(runID, step.Seq)
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, session := range r.labSessions {
		if session.runID == runID && session.identity.UID == expectedUID && id != botID {
			if session.seq > step.Seq {
				return RunBot{}, testlab.AlreadyRecorded{Seq: step.Seq}
			}
			delete(r.labSessions, id)
		}
	}
	r.labSessions[botID] = labSession{runID: runID, mobile: in.Mobile, device: device, identity: identity, seq: step.Seq}
	return RunBot{ID: botID, UID: expectedUID}, nil
}

type labLoginRequestKey struct{}

func labBotID(runID string, seq int) string {
	return runID + ":" + strconv.Itoa(seq)
}

func (r *MobileRun) recordedLabLogin(runID string, seq int, uid uint64) (RunBot, error) {
	id := labBotID(runID, seq)
	r.mu.Lock()
	session := r.labSessions[id]
	r.mu.Unlock()
	if session.identity.UID == uid {
		return RunBot{ID: id, UID: uid}, nil
	}
	return RunBot{}, testlab.AlreadyRecorded{Seq: seq}
}

func (r *MobileRun) Call(ctx context.Context, in RunRequest) (CallOutput, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	if in.RunID == "" {
		if !r.legacySessionAuthorized(ctx, in.BotID) {
			return CallOutput{}, testlab.ErrSession
		}
		if in.OpID != "" || in.Language != "" || in.Platform != "" {
			return CallOutput{}, errors.New("invalid_run")
		}
		return r.Run.call(ctx, in, nil, nil)
	}
	if !r.lab.Accepting() {
		return CallOutput{}, testlab.ErrUnavailable
	}
	if in.Platform == "" {
		in.Platform = "ios"
	}
	if in.Language == "" {
		in.Language = "zh_cn"
	}
	if in.Platform != "ios" || in.Language != "zh_cn" {
		return CallOutput{}, errors.New("unsupported_profile")
	}
	return r.Run.call(ctx, in, r, r.lab)
}

func (r *MobileRun) beginLabApp(ctx context.Context, ledger labAppLedger, in RunRequest, version string, evidence testlab.Evidence) (labSession, testlab.Step, error) {
	in.ClientVersion = version
	fingerprint := r.fingerprint(struct {
		Request            RunRequest
		Language, Platform string
	}{in, in.Language, in.Platform})
	step, recorded, err := ledger.LookupStep(ctx, in.RunID, in.OpID, "app", fingerprint)
	if err != nil {
		return labSession{}, step, err
	}
	if recorded {
		return labSession{}, step, testlab.AlreadyRecorded{Seq: step.Seq}
	}
	r.mu.Lock()
	session := r.labSessions[in.BotID]
	r.mu.Unlock()
	if session.runID != in.RunID || !r.LabSessionAuthorized(ctx, session.mobile) {
		return labSession{}, step, testlab.ErrSession
	}
	step, recorded, err = ledger.BeginStep(ctx, testlab.StepInput{RunID: in.RunID, OpID: in.OpID, UID: strconv.FormatUint(session.identity.UID, 10), Kind: "app", Fingerprint: fingerprint, Evidence: evidence})
	if recorded {
		err = testlab.AlreadyRecorded{Seq: step.Seq}
	}
	return session, step, err
}

func (r *MobileRun) UpdateLabRun(ctx context.Context, in testlab.UpdateRunInput) (testlab.Run, error) {
	r.labMu.RLock()
	defer r.labMu.RUnlock()
	if r.lab == nil {
		return testlab.Run{}, testlab.ErrUnavailable
	}
	in.VerifiedUIDs = nil
	if in.Action == "resume" {
		r.mu.Lock()
		for _, session := range r.labSessions {
			if session.runID == in.RunID && r.LabSessionAuthorized(ctx, session.mobile) {
				in.VerifiedUIDs = append(in.VerifiedUIDs, strconv.FormatUint(session.identity.UID, 10))
			}
		}
		r.mu.Unlock()
	}
	run, err := r.lab.UpdateRun(ctx, in)
	if err == nil && (run.Status == "stopped" || run.Status == "passed" || run.Status == "failed" || run.Status == "expired") {
		r.mu.Lock()
		for id, session := range r.labSessions {
			if session.runID == run.RunID {
				delete(r.labSessions, id)
			}
		}
		r.mu.Unlock()
	}
	return run, err
}

func finishLabStep(ctx context.Context, store labStepCompletion, runID string, seq int, outcome string, evidence testlab.Evidence, started time.Time) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := store.CompleteStep(finish, runID, seq, outcome, evidence, time.Since(started)); err != nil {
		return testlab.ErrBlocked
	}
	return nil
}

var labTraceID = regexp.MustCompile(`^(?:[a-fA-F0-9]{16,64}|[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12})$`)

func classifyLabResponse(raw []byte, truncated bool, token string, evidence *testlab.Evidence) string {
	var reply struct {
		Success *bool           `json:"success"`
		Code    json.RawMessage `json:"code"`
		TraceID string          `json:"trace_id"`
	}
	if truncated || json.Unmarshal(raw, &reply) != nil || reply.Success == nil {
		return "unknown"
	}
	code := strings.Trim(string(reply.Code), `"`)
	if _, err := strconv.ParseInt(code, 10, 32); err == nil && code != token {
		evidence.BusinessCode = code
	}
	if reply.TraceID != token && labTraceID.MatchString(reply.TraceID) {
		evidence.TraceID = reply.TraceID
	}
	if evidence.HTTPStatus < 200 || evidence.HTTPStatus >= 300 {
		return "unknown"
	}
	if !*reply.Success {
		evidence.ReasonCode = "business_rejected"
		return "failed"
	}
	evidence.ReasonCode = ""
	return "passed"
}
