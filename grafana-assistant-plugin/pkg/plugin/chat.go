package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"

	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/mcp"
	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/skill"
	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/zcode"
)

// HistoryMessage is a single prior conversation turn forwarded by the
// frontend so a fresh ZCode session can be seeded with context.
type HistoryMessage struct {
	Role    string `json:"role"` // user | assistant
	Content string `json:"content"`
}

// chatRequest is the JSON body for POST /api/chat.
type chatRequest struct {
	Prompt    string           `json:"prompt"`
	SessionID string           `json:"sessionId,omitempty"`
	Model     string           `json:"model,omitempty"`
	Mode      string           `json:"mode,omitempty"`
	History   []HistoryMessage `json:"history,omitempty"`
}

// chatResponse is the JSON body returned by POST /api/chat.
type chatResponse struct {
	SessionID string            `json:"sessionId"`
	Response  string            `json:"response"`
	ToolCalls []zcode.ToolCall  `json:"toolCalls"`
	Error     string            `json:"error,omitempty"`
	Duration  int64             `json:"durationMs,omitempty"`
}

// handleChat executes a single agent turn against the ZCode agent, with the
// configured MCP servers (Grafana + observability) injected on session/create.
func (p *Plugin) handleChat(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender, settings AppSettings) error {
	var body chatRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return sendJSON(sender, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
	}
	if strings.TrimSpace(body.Prompt) == "" {
		return sendJSON(sender, http.StatusBadRequest, map[string]any{"error": "prompt is required"})
	}

	mode := body.Mode
	if mode == "" {
		mode = settings.Mode
	}
	model := body.Model
	if model == "" {
		model = settings.Model
	}

	timeout := time.Duration(settings.AgentTimeoutSeconds) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, err := p.runAgentTurn(runCtx, settings, model, mode, body.Prompt, body.History)
	if err != nil {
		return sendJSON(sender, http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}

	resp := chatResponse{
		SessionID: result.SessionID,
		Response:  result.Response,
		ToolCalls: result.ToolCalls,
		Error:     result.Error,
		Duration:  result.Duration,
	}
	return sendJSON(sender, http.StatusOK, resp)
}

// sseHeartbeatInterval is how often a comment frame is written while the agent
// is idle (thinking or running a slow tool). It keeps intermediaries — nginx,
// APISIX, cloud load balancers — from closing a stream that looks dead; their
// read timeouts apply to the gap between two reads, not the total duration.
const sseHeartbeatInterval = 20 * time.Second

// handleChatStream runs a single agent turn and streams progress back to the
// frontend as Server-Sent Events (one SSE frame per CallResourceResponse).
func (p *Plugin) handleChatStream(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender, settings AppSettings) error {
	var body chatRequest
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return sendJSON(sender, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
	}
	if strings.TrimSpace(body.Prompt) == "" {
		return sendJSON(sender, http.StatusBadRequest, map[string]any{"error": "prompt is required"})
	}

	mode := body.Mode
	if mode == "" {
		mode = settings.Mode
	}
	model := body.Model
	if model == "" {
		model = settings.Model
	}

	timeout := time.Duration(settings.AgentTimeoutSeconds) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// sender.Send is not safe for concurrent use, and the heartbeat goroutine
	// below writes to the same stream as emit.
	var sendMu sync.Mutex
	send := func(res *backend.CallResourceResponse) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return sender.Send(res)
	}

	// Establish the SSE contract on the first frame (headers only, empty body).
	if err := send(&backend.CallResourceResponse{
		Status: http.StatusOK,
		Headers: map[string][]string{
			"Content-Type":      []string{"text/event-stream"},
			"Cache-Control":     []string{"no-cache"},
			"Connection":        []string{"keep-alive"},
			"X-Accel-Buffering": []string{"no"},
		},
	}); err != nil {
		return err
	}

	emit := func(ev zcode.StreamEvent) {
		data, merr := json.Marshal(ev)
		if merr != nil {
			return
		}
		frame := fmt.Sprintf("data: %s\n\n", data)
		if serr := send(&backend.CallResourceResponse{Status: http.StatusOK, Body: []byte(frame)}); serr != nil {
			debugLogf("stream send error: %v", serr)
		}
	}

	// A comment frame ("": no field) is ignored by the frontend parser but keeps
	// the TCP connection warm through proxies while the agent is silent.
	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(sseHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatStop:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if serr := send(&backend.CallResourceResponse{Status: http.StatusOK, Body: []byte(": ping\n\n")}); serr != nil {
					debugLogf("stream heartbeat error: %v", serr)
					return
				}
			}
		}
	}()
	defer func() {
		close(heartbeatStop)
		<-heartbeatDone
	}()

	if err := p.runAgentTurnStream(runCtx, settings, model, mode, body.Prompt, body.History, emit); err != nil {
		if runCtx.Err() == context.DeadlineExceeded || ctx.Err() == context.DeadlineExceeded {
			emit(zcode.StreamEvent{Type: "error", Error: "agent turn timed out"})
		} else {
			emit(zcode.StreamEvent{Type: "error", Error: err.Error()})
		}
	}
	return nil
}

// runAgentTurn spawns the ZCode CLI, creates a session with the configured MCP
// servers, and runs one turn.
func (p *Plugin) runAgentTurn(ctx context.Context, settings AppSettings, model, mode, prompt string, history []HistoryMessage) (*turnOutcome, error) {
	workspace := settings.WorkspacePath
	if workspace == "" {
		workspace = os.TempDir()
	}
	debugLogf("runAgentTurn start: cmd=%q model=%q mode=%q workspace=%q", settings.ZCodeCLIPath, model, mode, workspace)

	env, err := buildCLIEnv(settings, model)
	if err != nil {
		return nil, err
	}
	cli, err := zcode.Start(ctx, zcode.StartOptions{
		CmdPath: settings.ZCodeCLIPath,
		Args:    settings.ZCodeArgs,
		Env:     env,
		Dir:     workspace,
	})
	if err != nil {
		debugLogf("zcode.Start error: %v", err)
		return nil, err
	}
	defer cli.Close()
	debugLogf("zcode.Start ok")

	providerID, modelID := resolveProviderModel(settings, model)
	debugLogf("resolved provider=%q model=%q historyLen=%d", providerID, modelID, len(history))
	createParams := zcode.SessionCreateParams{
		Workspace: zcode.WorkspaceRef{
			WorkspacePath: workspace,
			WorkspaceKey:  workspace,
		},
		Mode:            mode,
		Model: &zcode.ModelSelection{
			ProviderID: providerID,
			ModelID:    modelID,
			Options:    &zcode.ModelSelectionOptions{ReasoningLevel: "disabled"},
		},
		ThoughtLevel:    "disabled",
		MCPServers:      toZCodeMCPServers(settings.MCPServers),
	}
	if raw, merr := json.Marshal(createParams); merr == nil {
		debugLogf("CreateSession params: %s", string(raw))
	}
	sess, err := cli.CreateSession(ctx, createParams)
	if err != nil {
		debugLogf("CreateSession error: %v", err)
		return nil, err
	}
	debugLogf("CreateSession ok: sessionId=%q", sess.SessionID)

	prompt = buildPrompt(prompt, history)
	res, err := sess.RunTurn(ctx, prompt)
	if err != nil {
		debugLogf("RunTurn error: %v stderr=%s", err, cli.Stderr())
		return nil, err
	}
	debugLogf("RunTurn ok: response=%q error=%q duration=%dms stderr=%s", res.Response, res.Error, res.Duration, cli.Stderr())

	return &turnOutcome{
		SessionID: sess.SessionID,
		Response:  res.Response,
		ToolCalls: res.ToolCalls,
		Error:     res.Error,
		Duration:  res.Duration,
	}, nil
}

// runAgentTurnStream is like runAgentTurn but emits streaming events via emit as
// the turn progresses instead of aggregating them into a single result.
func (p *Plugin) runAgentTurnStream(ctx context.Context, settings AppSettings, model, mode, prompt string, history []HistoryMessage, emit func(zcode.StreamEvent)) error {
	workspace := settings.WorkspacePath
	if workspace == "" {
		workspace = os.TempDir()
	}
	debugLogf("runAgentTurnStream start: cmd=%q model=%q mode=%q workspace=%q", settings.ZCodeCLIPath, model, mode, workspace)

	env, err := buildCLIEnv(settings, model)
	if err != nil {
		return err
	}
	cli, err := zcode.Start(ctx, zcode.StartOptions{
		CmdPath: settings.ZCodeCLIPath,
		Args:    settings.ZCodeArgs,
		Env:     env,
		Dir:     workspace,
	})
	if err != nil {
		debugLogf("zcode.Start error: %v", err)
		return err
	}
	defer cli.Close()
	debugLogf("zcode.Start ok")

	providerID, modelID := resolveProviderModel(settings, model)
	sess, err := cli.CreateSession(ctx, zcode.SessionCreateParams{
		Workspace: zcode.WorkspaceRef{
			WorkspacePath: workspace,
			WorkspaceKey:  workspace,
		},
		Mode:            mode,
		Model: &zcode.ModelSelection{
			ProviderID: providerID,
			ModelID:    modelID,
			Options:    &zcode.ModelSelectionOptions{ReasoningLevel: "disabled"},
		},
		ThoughtLevel:    "disabled",
		MCPServers:      toZCodeMCPServers(settings.MCPServers),
	})
	if err != nil {
		debugLogf("CreateSession error: %v", err)
		return err
	}
	debugLogf("CreateSession ok: sessionId=%q", sess.SessionID)

	prompt = buildPrompt(prompt, history)
	debugLogf("buildPrompt: historyLen=%d -> promptChars=%d", len(history), len(prompt))
	if err := sess.RunTurnStream(ctx, prompt, emit); err != nil {
		debugLogf("RunTurnStream error: %v", err)
		return err
	}
	debugLogf("RunTurnStream ok")
	return nil
}

// turnOutcome is the internal result of a turn.
type turnOutcome struct {
	SessionID string
	Response  string
	ToolCalls []zcode.ToolCall
	Error     string
	Duration  int64
}

// buildPrompt prepends the prior conversation turns as a transcript so a fresh
// ZCode session retains cross-turn context. The frontend forwards history on
// every request; we inject it into the prompt text rather than using the
// protocol's importedHistory field, because importedHistory triggers the
// agent's resume path which clears the session model selection (and thus
// "Select a model before continuing").
func buildPrompt(prompt string, history []HistoryMessage) string {
	const maxHistoryChars = 12000

	// Filter to meaningful user/assistant turns (drop empty/other roles).
	turns := make([]HistoryMessage, 0, len(history))
	total := 0
	for _, h := range history {
		if h.Role != "user" && h.Role != "assistant" {
			continue
		}
		c := strings.TrimSpace(h.Content)
		if c == "" {
			continue
		}
		turns = append(turns, HistoryMessage{Role: h.Role, Content: c})
		total += len(c)
	}
	if len(turns) == 0 {
		return prompt
	}

	// Drop oldest turns while over budget, always keeping the most recent.
	for total > maxHistoryChars && len(turns) > 1 {
		total -= len(turns[0].Content)
		turns = turns[1:]
	}

	var b strings.Builder
	b.WriteString("以下是本次对话之前的上下文（仅供理解，请勿复述历史，直接处理最后的当前请求）：\n\n")
	for _, t := range turns {
		if t.Role == "assistant" {
			b.WriteString("助手：")
		} else {
			b.WriteString("用户：")
		}
		b.WriteString(t.Content)
		b.WriteString("\n\n")
	}
	b.WriteString("当前用户请求：\n")
	b.WriteString(prompt)
	return b.String()
}

// toZCodeMCPServers converts plugin MCP config into the ZCode protocol shape.
func toZCodeMCPServers(servers []mcp.Server) []zcode.MCPServer {
	out := make([]zcode.MCPServer, 0, len(servers))
	for _, s := range servers {
		zs := zcode.MCPServer{
			Name:            s.Name,
			Type:            s.Type,
			Command:         s.Command,
			Args:            s.Args,
			URL:             s.URL,
			Isolation:       s.Isolation,
			ProtocolVersion: s.ProtocolVersion,
			TimeoutMs:       s.TimeoutMs,
		}
		for _, e := range s.Env {
			zs.Env = append(zs.Env, zcode.MCPEntry{Name: e.Name, Value: e.Value})
		}
		for _, h := range s.Headers {
			zs.Headers = append(zs.Headers, zcode.MCPEntry{Name: h.Name, Value: h.Value})
		}
		out = append(out, zs)
	}
	return out
}

// buildCLIEnv builds the child process environment for the ZCode agent-server.
// ZCode resolves its LLM backend from provider config FILES (not OPENAI_* env
// vars), so we materialize a built-in + personal provider config into a temp
// dir and point the process at them via ZCODE_*_PROVIDER_CONFIG_FILE.
func buildCLIEnv(settings AppSettings, model string) ([]string, error) {
	builtinPath, personalPath, err := writeProviderConfig(settings, model)
	if err != nil {
		return nil, fmt.Errorf("generate zcode provider config: %w", err)
	}

	// ZCode agent-server resolves its SQLite session DB via os.homedir() at
	// $HOME/.zcode/cli/db/db.sqlite and exits at startup if that path isn't
	// writable. The plugin backend runs as the grafana user whose HOME
	// (/usr/share/grafana) is read-only, so redirect HOME to a writable temp dir.
	homeDir := filepath.Join(os.TempDir(), "zcode-home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		return nil, fmt.Errorf("create zcode home dir: %w", err)
	}

	// Materialize user-configured skills into $HOME/.zcode/skills so the
	// agent-server discovers them at startup (ZCode scans that dir by default).
	if err := skill.WriteAll(settings.Skills, homeDir); err != nil {
		return nil, fmt.Errorf("write skills: %w", err)
	}

	env := replaceEnv(os.Environ(), "HOME", homeDir)
	return append(env,
		zcodeBuiltinProviderConfigFileEnv+"="+builtinPath,
		zcodePersonalProviderConfigFileEnv+"="+personalPath,
	), nil
}

// replaceEnv returns env with any existing entry for key removed and a single
// key=value entry appended. Needed because execve keeps duplicate keys and
// os.homedir()/getenv pick the first match on Linux.
func replaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, key+"="+value)
}

// debugLogf appends a diagnostic line to a fixed log file in the container so
// agent-turn progress can be inspected regardless of whether the plugin's
// stderr reaches the Grafana server log.
func debugLogf(format string, args ...any) {
	f, err := os.OpenFile("/tmp/zcode-plugin-debug.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
}
