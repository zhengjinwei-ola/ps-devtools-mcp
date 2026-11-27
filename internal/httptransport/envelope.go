package httptransport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	sdkjson "github.com/segmentio/encoding/json"
)

// Validate tool-call envelopes before the SDK wraps decode errors with raw
// params, which can contain phone numbers or other private arguments.
func validateMCPEnvelope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Body == nil {
			next.ServeHTTP(w, req)
			return
		}
		body := http.MaxBytesReader(w, req.Body, maxMCPRequestBody)
		defer body.Close()
		raw, err := io.ReadAll(body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "MCP request body too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "invalid MCP request body", http.StatusBadRequest)
			}
			return
		}
		if !validMCPEnvelope(raw) {
			http.Error(w, "invalid MCP request envelope", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		next.ServeHTTP(w, req)
	})
}

func validMCPEnvelope(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	messages := []json.RawMessage{raw}
	if bytes.TrimSpace(raw)[0] == '[' {
		if err := json.Unmarshal(raw, &messages); err != nil || len(messages) == 0 {
			return false
		}
	}
	for _, payload := range messages {
		msg, err := jsonrpc.DecodeMessage(payload)
		if err != nil {
			return false
		}
		call, ok := msg.(*jsonrpc.Request)
		if !ok || call.Method != "tools/call" {
			continue
		}
		// Match the SDK's case-sensitive decoding of wire fields.
		dec := sdkjson.NewDecoder(bytes.NewReader(call.Params))
		dec.DontMatchCaseInsensitiveStructFields()
		var params *mcp.CallToolParamsRaw
		if err := dec.Decode(&params); err != nil || params == nil || params.Name == "" {
			return false
		}
	}
	return true
}
