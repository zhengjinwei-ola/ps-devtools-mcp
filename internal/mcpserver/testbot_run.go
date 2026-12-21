package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
)

type enrollInput struct {
	Confirm bool `json:"confirm_side_effect" jsonschema:"explicitly authorize creating one account with a reserved 004 test number"`
}

type mobileEnrollInput struct {
	Confirm  bool   `json:"confirm_side_effect"`
	Mobile   string `json:"mobile,omitempty"`
	Password string `json:"password,omitempty"`
	Mode     string `json:"mode,omitempty"`
}

type runReportOutput struct {
	Report   testbot.RunReport `json:"report"`
	Markdown string            `json:"markdown"`
}

func addCandidatePreflightTool(server *toolRegistry, preflight *testbot.DevPreflight, principal func(context.Context) string) {
	// The typed SDK handler can echo raw arguments in validation errors.
	// Publish the schema but decode here and return only fixed error messages.
	server.AddTool(&mcp.Tool{
		Name:         "preflight_testbot_candidates",
		Description:  "Check 1 to 16 unique reserved test numbers in one area on 004. Returns statuses by input position only. Does not request SMS, log in, or create accounts.",
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema:  json.RawMessage(`{"type":"object","required":["area","numbers"],"additionalProperties":false,"properties":{"area":{"type":"string"},"numbers":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"string"}}}}`),
		OutputSchema: json.RawMessage(`{"type":"object","required":["candidates"],"properties":{"candidates":{"type":"array","items":{"type":"object","required":["index","status"],"properties":{"index":{"type":"integer"},"status":{"type":"string"}}}}}}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result := &mcp.CallToolResult{}
		if principal(ctx) == "" {
			result.SetError(errors.New("TestBot preflight is not available to this caller"))
			return result, nil
		}
		var in testbot.CandidatePreflightInput
		decoder := json.NewDecoder(bytes.NewReader(req.Params.Arguments))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&in); err != nil {
			setInvalidCallArguments(ctx)
			result.SetError(errors.New("invalid TestBot preflight arguments: expected area and an array of phone number strings"))
			return result, nil
		}
		out, err := preflight.Check(ctx, in)
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, errors.New("could not encode TestBot preflight result")
		}
		result.StructuredContent = out
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}

func addMobileRunTools(server *toolRegistry, run *testbot.MobileRun, principal func(context.Context) string) {
	addTool(server, &mcp.Tool{Name: "create_testbot", Description: "Start a 004 App session. Only reserved numbers can register. Outside the range, only explicitly configured accounts can use password login, including in auto mode."}, func(ctx context.Context, _ *mcp.CallToolRequest, in mobileEnrollInput) (*mcp.CallToolResult, testbot.RunBot, error) {
		if principal(ctx) == "" {
			return nil, testbot.RunBot{}, errors.New("TestBot run is not available to this caller")
		}
		if !in.Confirm {
			return nil, testbot.RunBot{}, errors.New("confirm_side_effect is required to enroll a test account")
		}
		bot, err := run.EnrollMobile(ctx, testbot.MobileEnrollmentInput{Mobile: in.Mobile, Password: in.Password, Mode: in.Mode})
		return nil, bot, err
	})
	addTool(server, &mcp.Tool{Name: "call_testbot_request", OutputSchema: callTestBotAPIOutputSchema(), Description: "Execute an App request as an enrolled Bot."}, func(ctx context.Context, _ *mcp.CallToolRequest, in testbot.RunRequest) (*mcp.CallToolResult, testbot.CallOutput, error) {
		if principal(ctx) == "" {
			return nil, testbot.CallOutput{}, errors.New("TestBot run is not available to this caller")
		}
		out, err := run.Call(ctx, in)
		return nil, out, err
	})
	addTool(server, &mcp.Tool{Name: "get_testbot_run_report", Description: "Read the redacted TestBot run report."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, runReportOutput, error) {
		if principal(ctx) == "" {
			return nil, runReportOutput{}, errors.New("TestBot run is not available to this caller")
		}
		report := run.Report()
		return nil, runReportOutput{Report: report, Markdown: report.Markdown()}, nil
	})
}

func addRunTools(server *toolRegistry, run *testbot.Run, principal func(context.Context) string) {
	check := func(ctx context.Context) error {
		if principal(ctx) == "" {
			return errors.New("TestBot run is not available to this caller")
		}
		return nil
	}
	addTool(server, &mcp.Tool{Name: "create_testbot", Description: "Enroll one reserved 004 test account. Requests a verification code before registering and starting an independent App session."}, func(ctx context.Context, _ *mcp.CallToolRequest, in enrollInput) (*mcp.CallToolResult, testbot.RunBot, error) {
		if err := check(ctx); err != nil {
			return nil, testbot.RunBot{}, err
		}
		if !in.Confirm {
			return nil, testbot.RunBot{}, errors.New("confirm_side_effect is required to enroll a test account")
		}
		bot, err := run.Enroll(ctx)
		return nil, bot, err
	})
	addTool(server, &mcp.Tool{Name: "call_testbot_request", Description: "Execute one App business request on the fixed 004 test origin as an enrolled Bot. Explicit confirmation is required for every unclassified request.", OutputSchema: callTestBotAPIOutputSchema()}, func(ctx context.Context, _ *mcp.CallToolRequest, in testbot.RunRequest) (*mcp.CallToolResult, testbot.CallOutput, error) {
		if err := check(ctx); err != nil {
			return nil, testbot.CallOutput{}, err
		}
		result, err := run.Call(ctx, in)
		return nil, result, err
	})
	addTool(server, &mcp.Tool{Name: "get_testbot_run_report", Description: "Read the current in-memory run's Bot roster and redacted execution timeline as structured JSON and Markdown."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, runReportOutput, error) {
		if err := check(ctx); err != nil {
			return nil, runReportOutput{}, err
		}
		report := run.Report()
		return nil, runReportOutput{Report: report, Markdown: report.Markdown()}, nil
	})
}
