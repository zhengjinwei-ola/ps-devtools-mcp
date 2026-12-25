package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type labEnrollInput struct {
	mobileEnrollInput
	RunID       string `json:"run_id,omitempty"`
	ExpectedUID string `json:"expected_uid,omitempty"`
	OpID        string `json:"op_id,omitempty"`
}

type labRequestInput struct {
	testbot.RunRequest
	RunID    string `json:"run_id,omitempty"`
	OpID     string `json:"op_id,omitempty"`
	Language string `json:"language,omitempty"`
	Platform string `json:"platform,omitempty"`
}

type labReportInput struct {
	RunID    string `json:"run_id,omitempty"`
	AfterSeq int    `json:"after_seq,omitempty"`
}

type saveBotInput struct {
	Confirm  bool     `json:"confirm_side_effect"`
	BotID    string   `json:"bot_id,omitempty"`
	UID      string   `json:"uid,omitempty"`
	Revision uint64   `json:"revision,omitempty"`
	Alias    string   `json:"alias,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Note     string   `json:"note,omitempty"`
}

type listRunsInput struct {
	Status string `json:"status,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type createRunInput struct {
	Confirm   bool     `json:"confirm_side_effect"`
	CreateKey string   `json:"create_key"`
	Title     string   `json:"title"`
	UIDs      []string `json:"uids"`
	Budget    int      `json:"budget,omitempty"`
}

type updateRunInput struct {
	Confirm     bool   `json:"confirm_side_effect"`
	RunID       string `json:"run_id"`
	OpID        string `json:"op_id"`
	ExpectedSeq int    `json:"expected_seq"`
	Action      string `json:"action"`
	TargetSeq   int    `json:"target_seq,omitempty"`
	Result      string `json:"result,omitempty"`
	EvidenceRef string `json:"evidence_ref,omitempty"`
}

type labArguments map[string]json.RawMessage

func (a labArguments) hasAny(names ...string) bool {
	for _, name := range names {
		if _, present := a[name]; present {
			return true
		}
	}
	return false
}

func objectSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil || schema.Type != "object" {
		panic(fmt.Sprintf("invalid Test Lab object schema: %v", err))
	}
	return schema
}

func objectAlternatives(schemas ...any) map[string]any {
	return map[string]any{"type": "object", "anyOf": schemas}
}

type recordedOutput struct {
	AlreadyRecorded bool `json:"already_recorded"`
	Seq             int  `json:"seq"`
}

type labErrorOutput struct {
	Code string `json:"code"`
	UID  string `json:"uid,omitempty"`
}

func addLabTool[In any](registry *toolRegistry, tool *mcp.Tool, principal func(context.Context) string,
	handler func(context.Context, string, In, labArguments) (any, error),
) {
	schema := objectSchema[In]()
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("invalid %s input schema: %v", tool.Name, err))
	}
	tool.InputSchema = schema
	// The typed SDK adapter may include raw arguments in validation errors.
	registry.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		actor := principal(ctx)
		if actor == "" {
			return labToolError(errLabForbidden), nil
		}
		raw := req.Params.Arguments
		if len(raw) == 0 {
			raw = json.RawMessage(`{}`)
		}
		var instance any
		var arguments labArguments
		var in In
		if json.Unmarshal(raw, &instance) != nil || resolved.Validate(instance) != nil ||
			json.Unmarshal(raw, &arguments) != nil || json.Unmarshal(raw, &in) != nil {
			setInvalidCallArguments(ctx)
			return labToolError(errLabArguments), nil
		}
		out, err := handler(ctx, actor, in, arguments)
		if err != nil {
			var recorded testlab.AlreadyRecorded
			if !errors.As(err, &recorded) {
				return labToolError(err), nil
			}
			out = recordedOutput{AlreadyRecorded: true, Seq: recorded.Seq}
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return labToolError(testlab.ErrUnavailable), nil
		}
		return &mcp.CallToolResult{
			StructuredContent: out,
			Content:           []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		}, nil
	})
}

var (
	errLabArguments     = errors.New("invalid_arguments")
	errLabForbidden     = errors.New("TestBot run is not available to this caller")
	errLabConfirm       = errors.New("confirm_side_effect is required")
	errLabEnrollConfirm = errors.New("confirm_side_effect is required to enroll a test account")
)

func labToolError(err error) *mcp.CallToolResult {
	result := &mcp.CallToolResult{}
	var busy *testlab.BusyError
	if errors.As(err, &busy) {
		result.SetError(testlab.ErrBotBusy)
		if uid, parseErr := strconv.ParseUint(busy.UID, 10, 64); parseErr == nil && uid != 0 {
			result.StructuredContent = labErrorOutput{Code: testlab.ErrBotBusy.Error(), UID: strconv.FormatUint(uid, 10)}
		}
		return result
	}
	for _, public := range []error{
		testlab.ErrInvalid, testlab.ErrUnavailable, testlab.ErrBotBusy,
		testlab.ErrNotFound, testlab.ErrConflict, testlab.ErrBlocked, testlab.ErrBudget,
		testlab.ErrRateLimited, testlab.ErrStaleSequence, testlab.ErrInvalidBot,
		testlab.ErrStaleRevision, testlab.ErrBotConflict, testlab.ErrUIDMismatch, testlab.ErrSession,
		errLabArguments, errLabForbidden, errLabConfirm, errLabEnrollConfirm,
	} {
		if errors.Is(err, public) {
			result.SetError(public)
			return result
		}
	}
	switch err.Error() {
	case "uid_mismatch", "unsupported_profile",
		"mobile is not authorized for TestBot login", "password is required",
		"confirm_side_effect is required for unclassified App requests",
		"unknown Bot or run request limit reached", "invalid request body",
		"expected GET or POST", "expected a path under a configured test App route prefix",
		"invalid client_version: expected four decimal components from 0 to 255 without leading zeros",
		"invalid TestBot mobile number", "invalid TestBot enrollment mode",
		"mobile is not reserved for TestBot registration", "mobile is already used by this run",
		"could not determine mobile account state", "mobile is already registered",
		"TestBot registration password is not configured", "verification-code request failed",
		"registration/login failed", "mobile account is already used by this run",
		"client query fields are server-managed", "request body too large",
		"invalid query or query too large", "invalid App request",
		"App request did not return a response; state may have changed", "could not read App response":
		result.SetError(err)
	default:
		result.SetError(errors.New("testbot_operation_failed"))
	}
	return result
}

func addLabTools(server *toolRegistry, mobile *testbot.MobileRun, lab *testlab.Store, ready func() bool, principal func(context.Context) string) {
	available := func() bool { return lab != nil && (ready == nil || ready()) }
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	addLabTool(server, &mcp.Tool{
		Name: "create_testbot", Description: "Start a ps-dev App session. Registration and password login both require a number in the effective TestBot ranges. An explicit Lab Run accepts password login for its expected UID only.",
		OutputSchema: objectAlternatives(objectSchema[testbot.RunBot](), objectSchema[recordedOutput]()),
	}, principal, func(ctx context.Context, _ string, in labEnrollInput, args labArguments) (any, error) {
		if lab == nil {
			return nil, testlab.ErrUnavailable
		}
		if !in.Confirm {
			return nil, errLabEnrollConfirm
		}
		enroll := testbot.MobileEnrollmentInput{Mobile: in.Mobile, Password: in.Password, Mode: in.Mode}
		if !args.hasAny("run_id", "expected_uid", "op_id") {
			return mobile.EnrollMobile(ctx, enroll)
		}
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		uid, err := strconv.ParseUint(in.ExpectedUID, 10, 64)
		if err != nil || uid == 0 || strconv.FormatUint(uid, 10) != in.ExpectedUID || in.RunID == "" || in.OpID == "" {
			return nil, errLabArguments
		}
		return mobile.EnrollLab(ctx, enroll, in.RunID, in.OpID, uid)
	})
	addLabTool(server, &mcp.Tool{
		Name: "call_testbot_request", Description: "Execute one App request as an enrolled Bot. Explicit Lab requests require a Run ID, operation ID, and confirmation. Read the report after an unknown result.",
		OutputSchema: objectAlternatives(callTestBotAPIOutputSchema(), objectSchema[recordedOutput]()),
	}, principal, func(ctx context.Context, _ string, in labRequestInput, args labArguments) (any, error) {
		if lab == nil {
			return nil, testlab.ErrUnavailable
		}
		request := in.RunRequest
		if args.hasAny("run_id", "op_id", "language", "platform") {
			if !available() {
				return nil, testlab.ErrUnavailable
			}
			if in.RunID == "" || in.OpID == "" {
				return nil, errLabArguments
			}
			request.RunID, request.OpID = in.RunID, in.OpID
			request.Language, request.Platform = in.Language, in.Platform
		}
		return mobile.Call(ctx, request)
	})
	addLabTool(server, &mcp.Tool{
		Name: "get_testbot_run_report", Description: "Read the legacy TestBot report or a page of redacted evidence for an explicit Lab Run.",
		Annotations: readOnly, OutputSchema: objectAlternatives(objectSchema[runReportOutput](), objectSchema[testlab.Report]()),
	}, principal, func(ctx context.Context, _ string, in labReportInput, args labArguments) (any, error) {
		if !args.hasAny("run_id", "after_seq") {
			report := mobile.Report()
			return runReportOutput{Report: report, Markdown: report.Markdown()}, nil
		}
		if in.RunID == "" || in.AfterSeq < 0 {
			return nil, errLabArguments
		}
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		return lab.Report(ctx, in.RunID, in.AfterSeq)
	})
	addLabTool(server, &mcp.Tool{
		Name: "list_testbots", Description: "List one page of verified Test Lab accounts. An optional refresh samples read-only account data.",
		Annotations: readOnly, OutputSchema: objectSchema[testlab.BotPage](),
	}, principal, func(ctx context.Context, _ string, in testlab.ListBotsInput, _ labArguments) (any, error) {
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		return lab.ListBots(ctx, in)
	})
	addLabTool(server, &mcp.Tool{
		Name: "save_testbot", Description: "Register a verified bot_id or edit an existing UID with its current revision.",
		OutputSchema: objectSchema[testlab.Bot](),
	}, principal, func(ctx context.Context, _ string, in saveBotInput, args labArguments) (any, error) {
		if !available() || !lab.Accepting() {
			return nil, testlab.ErrUnavailable
		}
		if !in.Confirm {
			return nil, errLabConfirm
		}
		edit := testlab.EditBotInput{UID: in.UID, Revision: in.Revision, Alias: in.Alias, Tags: in.Tags, Note: in.Note}
		if args.hasAny("bot_id") {
			if in.BotID == "" || args.hasAny("uid", "revision") {
				return nil, errLabArguments
			}
			return mobile.RegisterLabBot(ctx, in.BotID, edit)
		}
		if in.UID == "" || in.Revision == 0 {
			return nil, errLabArguments
		}
		return lab.EditBot(ctx, edit)
	})
	addLabTool(server, &mcp.Tool{
		Name: "create_test_run", Description: "Create one Lab Run and reserve all selected UIDs atomically.",
		OutputSchema: objectSchema[testlab.Run](),
	}, principal, func(ctx context.Context, _ string, in createRunInput, _ labArguments) (any, error) {
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		if !in.Confirm {
			return nil, errLabConfirm
		}
		return lab.CreateRun(ctx, testlab.CreateRunInput{CreateKey: in.CreateKey, Title: in.Title, UIDs: in.UIDs, Budget: in.Budget})
	})
	addLabTool(server, &mcp.Tool{
		Name: "list_test_runs", Description: "List one page of Lab Runs, newest first.",
		Annotations: readOnly, OutputSchema: objectSchema[testlab.RunPage](),
	}, principal, func(ctx context.Context, _ string, in listRunsInput, _ labArguments) (any, error) {
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		return lab.ListRuns(ctx, in.Status, in.Cursor)
	})
	addLabTool(server, &mcp.Tool{
		Name: "update_test_run", Description: "Append an assertion or resolution, resume a verified Run, stop a Run, or finish a Run.",
		OutputSchema: objectSchema[testlab.Run](),
	}, principal, func(ctx context.Context, actor string, in updateRunInput, _ labArguments) (any, error) {
		if !available() {
			return nil, testlab.ErrUnavailable
		}
		if !in.Confirm {
			return nil, errLabConfirm
		}
		identity := sha256.Sum256([]byte(actor))
		return mobile.UpdateLabRun(ctx, testlab.UpdateRunInput{
			RunID: in.RunID, OpID: in.OpID, Action: in.Action, Result: in.Result, EvidenceRef: in.EvidenceRef,
			ExpectedSeq: in.ExpectedSeq, TargetSeq: in.TargetSeq, Identity: fmt.Sprintf("%x", identity[:16]),
		})
	})
}
