package zcode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"
)

// serve is a fake ZCode "agent-server" speaking NDJSON: it reads request
// frames from r and writes response/notification frames to w.
func serve(r io.Reader, w io.Writer) {
	in := bufio.NewScanner(r)
	out := bufio.NewWriter(w)
	for in.Scan() {
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(in.Bytes(), &env)

		switch env.Method {
		case "session/create":
			respond(out, env.ID, map[string]any{"session": map[string]any{"sessionId": "sess-1"}})
		case "session/subscribe":
			respond(out, env.ID, map[string]any{"sessionId": "sess-1", "eventSeq": 0, "events": []any{}})
		case "session/send":
			respond(out, env.ID, map[string]any{"sessionId": "sess-1", "accepted": true})
			notify(out, map[string]any{"sessionId": "sess-1", "type": "part.delta", "seq": 1,
				"payload": map[string]any{"messageId": "m1", "partId": "p1", "field": "text", "delta": "Hello "}})
			notify(out, map[string]any{"sessionId": "sess-1", "type": "tool.updated", "seq": 2,
				"payload": map[string]any{"kind": "scheduled", "toolName": "query_prometheus",
					"input": map[string]any{"expr": "up"}}})
			notify(out, map[string]any{"sessionId": "sess-1", "type": "turn.completed", "seq": 3,
				"payload": map[string]any{"response": "Hello! Metric up is healthy.", "tokenCount": 12}})
		default:
			respond(out, env.ID, map[string]any{})
		}
	}
}

func respond(out *bufio.Writer, id json.RawMessage, result any) {
	rb, _ := json.Marshal(result)
	_, _ = out.WriteString(fmt.Sprintf(`{"id":%s,"result":%s}`, string(id), string(rb)) + "\n")
	_ = out.Flush()
}

func notify(out *bufio.Writer, params any) {
	pb, _ := json.Marshal(params)
	_, _ = out.WriteString(fmt.Sprintf(`{"method":"session/event","params":%s}`, string(pb)) + "\n")
	_ = out.Flush()
}

// newTestClient wires a Client to an in-memory fake server over io.Pipe.
func newTestClient(t *testing.T) *Client {
	t.Helper()

	// client -> server (requests)
	clientToServerR, clientToServerW := io.Pipe()
	// server -> client (responses/notifications)
	serverToClientR, serverToClientW := io.Pipe()

	go serve(clientToServerR, serverToClientW)

	return newClient(clientToServerW, serverToClientR)
}

func TestRunTurnEndToEnd(t *testing.T) {
	cli := newTestClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := cli.CreateSession(ctx, SessionCreateParams{
		Workspace: WorkspaceRef{WorkspacePath: "/tmp", WorkspaceKey: "/tmp"},
		Mode:      "auto",
		MCPServers: []MCPServer{{
			Name:    "grafana",
			Command: "uvx",
			Args:    []string{"mcp-grafana"},
			Env:     []MCPEntry{{Name: "GRAFANA_URL", Value: "http://localhost:3000"}},
		}},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.SessionID != "sess-1" {
		t.Fatalf("unexpected session id %q", sess.SessionID)
	}

	res, err := sess.RunTurn(ctx, "Is my Prometheus up?")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Response != "Hello! Metric up is healthy." {
		t.Fatalf("unexpected response %q", res.Response)
	}
	if res.Text != "Hello " {
		t.Fatalf("unexpected streamed text %q", res.Text)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "query_prometheus" {
		t.Fatalf("unexpected tool calls %+v", res.ToolCalls)
	}
}

func TestMessageEnvelopeRoundTrip(t *testing.T) {
	req := Message{
		ID:     json.RawMessage(`"gfa-1"`),
		Method: "session/create",
		Params: json.RawMessage(`{"workspace":{"workspacePath":"/tmp"}}`),
	}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var back Message
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Method != "session/create" || string(back.ID) != `"gfa-1"` {
		t.Fatalf("bad round-trip: %+v", back)
	}
}

func TestMCPConfigShape(t *testing.T) {
	s := MCPServer{
		Name:    "grafana",
		Command: "uvx",
		Args:    []string{"mcp-grafana"},
		Env:     []MCPEntry{{Name: "GRAFANA_URL", Value: "http://localhost:3000"}},
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	env, ok := m["env"].([]any)
	if !ok || len(env) != 1 {
		t.Fatalf("env shape wrong: %s", string(b))
	}
	entry := env[0].(map[string]any)
	if entry["name"] != "GRAFANA_URL" || entry["value"] != "http://localhost:3000" {
		t.Fatalf("env entry shape wrong: %+v", entry)
	}
}

func TestBurstKeepsTerminalAndClosesOnEOF(t *testing.T) {
	r, w := io.Pipe()
	cli := newClient(io.Discard, r)
	defer cli.Close()
	go func() {
		defer w.Close()
		out := bufio.NewWriter(w)
		for i := 0; i < 600; i++ {
			notify(out, map[string]any{"type": EventPartDelta})
		}
		notify(out, map[string]any{"type": EventTurnCompleted})
	}()
	// Let the reader saturate the buffer before consuming.
	limit := time.After(3 * time.Second)
	for len(cli.notifications) < cap(cli.notifications) {
		select {
		case <-limit:
			t.Fatal("buffer did not fill")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	for i := 0; i <= 601; i++ {
		select {
		case msg, ok := <-cli.Notifications():
			if i == 601 {
				if ok {
					t.Fatal("expected EOF")
				}
				return
			}
			if !ok {
				t.Fatalf("dropped event %d", i)
			}
			if i == 600 {
				var ev SessionEvent
				if json.Unmarshal(msg.Params, &ev) != nil || ev.Type != EventTurnCompleted {
					t.Fatal("lost terminal event")
				}
			}
		case <-limit:
			t.Fatal("blocked after child exit")
		}
	}
}
