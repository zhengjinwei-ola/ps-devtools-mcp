package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

// toolRegistry tracks registrations alongside the SDK to avoid auditing names
// supplied by clients that are unknown or disabled in this process.
type toolRegistry struct {
	*mcp.Server
	typedTools map[string]bool
}

func (r *toolRegistry) AddTool(tool *mcp.Tool, handler mcp.ToolHandler) {
	r.typedTools[tool.Name] = false
	r.Server.AddTool(tool, handler)
}

func addTool[In, Out any](r *toolRegistry, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	r.typedTools[tool.Name] = true
	mcp.AddTool(r.Server, tool, func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		if audit, _ := ctx.Value(callAuditKey{}).(*callAuditState); audit != nil {
			audit.invalidArgs = false
		}
		return handler(ctx, req, input)
	})
}

type callAuditKey struct{}

type callAuditState struct {
	invalidArgs bool
}

func setInvalidCallArguments(ctx context.Context) {
	if audit, _ := ctx.Value(callAuditKey{}).(*callAuditState); audit != nil {
		audit.invalidArgs = true
	}
}

func (r *toolRegistry) callMiddleware(services Services) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			started := time.Now()
			var snapshot runtimeconfig.Snapshot
			call, _ := req.(*mcp.CallToolRequest)
			name := ""
			if call != nil && call.Params != nil {
				name = call.Params.Name
			}
			if services.Snapshot != nil {
				snapshot = services.Snapshot()
				ctx = runtimeconfig.Bind(ctx, snapshot)
			}
			typed, registered := r.typedTools[name]
			disabled := registered && snapshot.IsToolDisabled(name)
			principal := ""
			if services.Audit != nil && services.AuditPrincipal != nil {
				principal = services.AuditPrincipal(ctx)
			}
			var result mcp.Result
			var err error
			outcome := "success"
			if disabled {
				result = &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: "This tool is temporarily unavailable for maintenance."}},
				}
				outcome = "disabled"
			} else {
				if principal == "" {
					return next(ctx, method, req)
				}
				// The SDK reports typed argument failures via IsError. The typed
				// adapter clears this flag only when validation reached its handler.
				state := &callAuditState{invalidArgs: typed}
				result, err = next(context.WithValue(ctx, callAuditKey{}, state), method, req)
				switch toolResult, _ := result.(*mcp.CallToolResult); {
				case err != nil || state.invalidArgs:
					outcome = "protocol_error"
				case toolResult != nil && toolResult.IsError:
					outcome = "tool_error"
				}
			}
			if principal == "" {
				return result, err
			}
			if !registered {
				name = "unknown"
			}
			var id [16]byte
			rand.Read(id[:])
			services.Audit.Record(adminstore.Call{
				RequestID: hex.EncodeToString(id[:]), Tool: name, Actor: safeAuditActor(principal),
				StartedAt: started.UTC(), DurationMS: uint32(min(time.Since(started).Milliseconds(), math.MaxUint32)),
				Outcome: outcome, ConfigVersion: snapshot.Version,
			})
			return result, err
		}
	}
}

func safeAuditActor(name string) string {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 128 {
		return "<invalid-token-name>"
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.@-", r) {
			return "<invalid-token-name>"
		}
	}
	return name
}
