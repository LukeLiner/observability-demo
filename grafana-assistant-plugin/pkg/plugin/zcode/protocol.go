// Package zcode implements a minimal client for the ZCode agent protocol.
//
// The ZCode CLI exposes an "agent-server" mode that speaks newline-delimited
// JSON (NDJSON) over stdio. Frames use a JSON-RPC-like envelope:
//
//	request:      {"id": "...", "method": "session/create", "params": {...}}
//	response:     {"id": "...", "result": {...}}
//	error:        {"id": "...", "error": {"code": ..., "message": ...}}
//	notification: {"method": "session/event", "params": {...}}
//
// Sessions are driven via session/create -> session/subscribe -> session/send,
// with streamed progress delivered as "session/event" notifications
// (part.delta, tool.updated, turn.completed, turn.failed).
package zcode

import "encoding/json"

// Protocol method names (subset used by this client).
const (
	MethodSessionCreate    = "session/create"
	MethodSessionSubscribe = "session/subscribe"
	MethodSessionSend      = "session/send"
	MethodSessionStop      = "session/stop"
	MethodSessionRead      = "session/read"
	MethodMCPList          = "mcp/list"
	NotificationSessionEvent = "session/event"
)

// Message is a raw protocol frame.
type Message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// RPCError is the error payload of a response frame.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// WorkspaceRef identifies the agent working directory (workspacePath +
// workspaceKey) as required by session/create. workspaceKey is required by the
// protocol schema (non-empty string), so it is never omitted.
type WorkspaceRef struct {
	WorkspacePath string `json:"workspacePath"`
	WorkspaceKey  string `json:"workspaceKey"`
}

// MCPEntry is a name/value pair used by the protocol MCP server schema.
type MCPEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer mirrors the ZCode protocol zcodeProtocolMcpServerSchema union.
//
// The protocol union has two strict variants:
//
//	stdio:     { name, command, args, env, isolation?, protocolVersion?, timeoutMs? }
//	http/sse:  { name, type, url, headers, oauth?, isolation?, protocolVersion?, timeoutMs? }
//
// A "type" field is NOT allowed on the stdio variant, and args/env/headers are
// required (non-nil) arrays on their respective variants. MarshalJSON encodes
// the correct shape so strict parsing on the server never rejects the frame.
type MCPServer struct {
	Name            string     `json:"name"`
	Type            string     `json:"type,omitempty"` // "" | "stdio" | "http" | "sse"
	Command         string     `json:"command,omitempty"`
	Args            []string   `json:"args,omitempty"`
	Env             []MCPEntry `json:"env,omitempty"`
	URL             string     `json:"url,omitempty"`
	Headers         []MCPEntry `json:"headers,omitempty"`
	Isolation       string     `json:"isolation,omitempty"`
	ProtocolVersion string     `json:"protocolVersion,omitempty"`
	TimeoutMs       int        `json:"timeoutMs,omitempty"`
}

// MarshalJSON encodes the protocol-correct MCP server variant.
func (m MCPServer) MarshalJSON() ([]byte, error) {
	args := m.Args
	if args == nil {
		args = []string{}
	}
	env := m.Env
	if env == nil {
		env = []MCPEntry{}
	}
	headers := m.Headers
	if headers == nil {
		headers = []MCPEntry{}
	}

	if m.Type == "http" || m.Type == "sse" {
		return json.Marshal(struct {
			Name            string     `json:"name"`
			Type            string     `json:"type"`
			URL             string     `json:"url"`
			Headers         []MCPEntry `json:"headers"`
			Isolation       string     `json:"isolation,omitempty"`
			ProtocolVersion string     `json:"protocolVersion,omitempty"`
			TimeoutMs       int        `json:"timeoutMs,omitempty"`
		}{m.Name, m.Type, m.URL, headers, m.Isolation, m.ProtocolVersion, m.TimeoutMs})
	}

	// stdio (default): no "type" field, command/args/env required.
	return json.Marshal(struct {
		Name            string     `json:"name"`
		Command         string     `json:"command"`
		Args            []string   `json:"args"`
		Env             []MCPEntry `json:"env"`
		Isolation       string     `json:"isolation,omitempty"`
		ProtocolVersion string     `json:"protocolVersion,omitempty"`
		TimeoutMs       int        `json:"timeoutMs,omitempty"`
	}{m.Name, m.Command, args, env, m.Isolation, m.ProtocolVersion, m.TimeoutMs})
}

// ModelSelection selects the LLM backend for a session (session/create model
// field: { providerId, modelId, options?: { reasoningLevel?: string } }).
//
// The reasoningLevel MUST be set for registry-owned models whose
// optionSpecs.reasoningLevel declares values (e.g. deepseek/deepseek-v4-pro
// declares ["disabled", "enabled"]); otherwise the agent rejects the session
// with "Reasoning level is required".
type ModelSelection struct {
	ProviderID string                  `json:"providerId"`
	ModelID    string                  `json:"modelId"`
	Options    *ModelSelectionOptions  `json:"options,omitempty"`
}

// ModelSelectionOptions carries model-level option values (the only one the
// agent currently enforces is reasoningLevel).
type ModelSelectionOptions struct {
	ReasoningLevel string `json:"reasoningLevel"`
}

// SessionCreateParams is the params payload for session/create.
type SessionCreateParams struct {
	SessionID       string           `json:"sessionId,omitempty"`
	Workspace       WorkspaceRef     `json:"workspace"`
	Mode            string           `json:"mode,omitempty"` // plan | build | edit | auto
	Model           *ModelSelection  `json:"model,omitempty"`
	ThoughtLevel    string           `json:"thoughtLevel,omitempty"` // reasoningLevel value (e.g. "disabled")
	MCPServers      []MCPServer      `json:"mcpServers,omitempty"`
	ToolAllowlist   []string         `json:"toolAllowlist,omitempty"`
	ToolDenylist    []string         `json:"toolDenylist,omitempty"`
}

// SessionCreateResult is the result of session/create. The agent nests the
// session under a "session" object: { session: { sessionId, ... }, ... }.
type SessionCreateResult struct {
	Session struct {
		SessionID string `json:"sessionId"`
	} `json:"session"`
}

// SessionSendParams is the params payload for session/send. The model is
// supplied to the agent via the ZCODE_MODEL environment variable instead of
// the (object-typed) modelSelection protocol field.
type SessionSendParams struct {
	SessionID string `json:"sessionId"`
	Content   string `json:"content"`
}

// SessionSubscribeParams is the params payload for session/subscribe.
type SessionSubscribeParams struct {
	SessionID       string `json:"sessionId"`
	DeliveryKind    string `json:"deliveryKind,omitempty"` // desktop-continuous | web-remote-replayable
	AfterSeq        int64  `json:"afterSeq,omitempty"`
	IncludeSnapshot bool   `json:"includeSnapshot,omitempty"`
}

// SessionSubscribeResult is the result of session/subscribe.
type SessionSubscribeResult struct {
	SessionID string          `json:"sessionId"`
	EventSeq  int64           `json:"eventSeq"`
	Events    []SessionEvent  `json:"events"`
}
