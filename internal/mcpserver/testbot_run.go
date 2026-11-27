package mcpserver

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
)

type enrollInput struct {
	Confirm bool `json:"confirm_side_effect" jsonschema:"explicitly authorize creating one account with a reserved 004 test number"`
}

type runReportOutput struct {
	Report   testbot.RunReport `json:"report"`
	Markdown string            `json:"markdown"`
}

func addRunTools(server *mcp.Server, run *testbot.Run, owner string, principal func(context.Context) string) {
	check := func(ctx context.Context) error {
		if owner == "" || principal(ctx) != owner {
			return errors.New("TestBot run is not available to this caller")
		}
		return nil
	}
	mcp.AddTool(server, &mcp.Tool{Name: "create_testbot", Description: "Enroll one reserved 004 test account. Requests a verification code before registering and starting an independent App session."}, func(ctx context.Context, _ *mcp.CallToolRequest, in enrollInput) (*mcp.CallToolResult, testbot.RunBot, error) {
		if err := check(ctx); err != nil {
			return nil, testbot.RunBot{}, err
		}
		if !in.Confirm {
			return nil, testbot.RunBot{}, errors.New("confirm_side_effect is required to enroll a test account")
		}
		bot, err := run.Enroll(ctx)
		return nil, bot, err
	})
	mcp.AddTool(server, &mcp.Tool{Name: "call_testbot_request", Description: "Execute one App business request on the fixed 004 test origin as an enrolled Bot. Explicit confirmation is required for every unclassified request.", OutputSchema: callTestBotAPIOutputSchema()}, func(ctx context.Context, _ *mcp.CallToolRequest, in testbot.RunRequest) (*mcp.CallToolResult, testbot.CallOutput, error) {
		if err := check(ctx); err != nil {
			return nil, testbot.CallOutput{}, err
		}
		result, err := run.Call(ctx, in)
		return nil, result, err
	})
	mcp.AddTool(server, &mcp.Tool{Name: "get_testbot_run_report", Description: "Read the current in-memory run's Bot roster and redacted execution timeline as structured JSON and Markdown."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, runReportOutput, error) {
		if err := check(ctx); err != nil {
			return nil, runReportOutput{}, err
		}
		report := run.Report()
		return nil, runReportOutput{Report: report, Markdown: report.Markdown()}, nil
	})
}
