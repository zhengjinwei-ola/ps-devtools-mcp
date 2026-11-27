package main

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDefaultQueryURLUsesLoopback(t *testing.T) {
	const want = "http://127.0.0.1/gk/v1/external/testEnvQuery"
	if defaultQueryURL != want {
		t.Fatalf("defaultQueryURL = %q, want %q", defaultQueryURL, want)
	}
}

func TestPreflightConfigDoesNotDisableStdio(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStdioSubprocess$")
	cmd.Env = []string{
		"PS_MCP_TEST_STDIO_SUBPROCESS=1",
		"PS_MCP_TESTBOT_PREFLIGHT_AREA=99",
		`PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON=[{"prefix":"55501000","from":2,"to":4}]`,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-regression", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundExistingTool := false
	for _, tool := range tools.Tools {
		if tool.Name == "preflight_testbot_candidates" {
			t.Fatal("preflight must not be registered on stdio")
		}
		foundExistingTool = foundExistingTool || tool.Name == "get_mcp_info"
	}
	if !foundExistingTool {
		t.Fatal("existing tool missing from stdio startup")
	}
}

func TestStdioSubprocess(t *testing.T) {
	if os.Getenv("PS_MCP_TEST_STDIO_SUBPROCESS") != "1" {
		return
	}
	os.Args = []string{os.Args[0], "--transport=stdio"}
	main()
	os.Exit(0)
}
