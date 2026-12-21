package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

const flowInputSchema = `{"type":"object","additionalProperties":false,"required":["service"],"properties":{
 "service":{"type":"string","description":"Allowlisted Flow service name or supported legacy alias."},
 "processes":{"type":"array","items":{"type":"string"},"description":"Flow process selectors forwarded as DEPLOY_SERVER; omit or pass [] only for a fixed target."},
 "skip_tests":{"type":"boolean","description":"Deprecated compatibility field; ignored by Flow."},
 "keep_backups":{"type":"integer","description":"Deprecated compatibility field; only omitted, 0, or the former default 3 is accepted."}
}}`

func addFlowTool[Out any](server *toolRegistry, tool *mcp.Tool, call func(context.Context, testdeploy.DeploymentInput) (Out, error)) {
	tool.InputSchema = json.RawMessage(flowInputSchema)
	// Decode with a fixed error instead of echoing raw argument values in SDK
	// validation errors (for example if a caller mistakenly supplies a URL).
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result := &mcp.CallToolResult{}
		// Decode through raw fields so only the exact published names are accepted
		// and null cannot silently become an omitted process selection.
		var args map[string]json.RawMessage
		invalid := errors.New("invalid Flow deployment arguments; use service and the documented selection fields only")
		if json.Unmarshal(req.Params.Arguments, &args) != nil || len(args) == 0 {
			setInvalidCallArguments(ctx)
			result.SetError(invalid)
			return result, nil
		}
		var input testdeploy.DeploymentInput
		for key, raw := range args {
			var value any
			switch key {
			case "service":
				value = &input.Service
			case "processes":
				value = &input.Processes
			case "skip_tests":
				value = &input.SkipTests
			case "keep_backups":
				value = &input.KeepBackups
			}
			if value == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, value) != nil {
				setInvalidCallArguments(ctx)
				result.SetError(invalid)
				return result, nil
			}
		}
		if input.Service == "" {
			setInvalidCallArguments(ctx)
			result.SetError(invalid)
			return result, nil
		}
		out, err := call(ctx, input)
		if err != nil {
			result.SetError(err)
			return result, nil
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, errors.New("could not encode Flow deployment result")
		}
		result.StructuredContent = out
		result.Content = []mcp.Content{&mcp.TextContent{Text: string(raw)}}
		return result, nil
	})
}
