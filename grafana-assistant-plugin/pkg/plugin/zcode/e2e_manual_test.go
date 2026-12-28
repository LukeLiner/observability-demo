//go:build manual

package zcode

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestRealAgentServerE2E drives a real `zcode agent-server` process to verify
// the protocol client end-to-end: session/create params, server-initiated
// request handling (requestRuntimePreferences), and mcp/list.
//
// Run with: ZCODE_CLI_PATH=/path/to/zcode go test -tags manual ./pkg/plugin/zcode -run TestRealAgentServerE2E -v
func TestRealAgentServerE2E(t *testing.T) {
	zcodePath := os.Getenv("ZCODE_CLI_PATH")
	if zcodePath == "" {
		t.Skip("ZCODE_CLI_PATH not set")
	}

	workspace := "/tmp/zcode-e2e-ws"
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cli, err := Start(ctx, StartOptions{
		CmdPath: zcodePath,
		Env:     os.Environ(),
		Dir:     workspace,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer cli.Close()

	// session/create with the corrected shape: no model field, stdio MCP server
	// without a "type" field.
	resp, err := cli.Request(ctx, MethodSessionCreate, SessionCreateParams{
		Workspace: WorkspaceRef{WorkspacePath: workspace, WorkspaceKey: workspace},
		Mode:      "auto",
		MCPServers: []MCPServer{{
			Name:    "grafana",
			Command: "uvx",
			Args:    []string{"mcp-grafana"},
			Env:     []MCPEntry{},
		}},
	})
	if err != nil {
		t.Fatalf("session/create: %v", err)
	}
	var sess SessionCreateResult
	if err := json.Unmarshal(resp.Result, &sess); err != nil {
		t.Fatalf("unmarshal create result: %v", err)
	}
	if sess.Session.SessionID == "" {
		t.Fatalf("empty session id (raw=%s)", string(resp.Result))
	}
	t.Logf("session created: %s", sess.Session.SessionID)

	// The agent should have issued session/requestRuntimePreferences right after
	// create; our client must answer it so the flow is not blocked. The fact that
	// session/create returned promptly above already confirms the reverse RPC was
	// answered (otherwise it would hang). Exercise one more round-trip to be sure
	// the reader loop is still healthy.
	resp, err = cli.Request(ctx, MethodMCPList, map[string]any{
		"workspace": map[string]any{
			"workspacePath": workspace,
			"workspaceKey":  workspace,
		},
	})
	if err != nil {
		t.Fatalf("mcp/list: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("mcp/list returned error: %+v", resp.Error)
	}
	t.Logf("mcp/list result: %s", string(resp.Result))
}
