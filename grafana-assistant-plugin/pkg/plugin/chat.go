package plugin

import (
	"context"
	"encoding/json"
	"errors"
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
	SaveMarkdown bool             `json:"saveMarkdown,omitempty"`
	Prompt       string           `json:"prompt"`
	SessionID    string           `json:"sessionId,omitempty"`
	Model        string           `json:"model,omitempty"`
	Mode         string           `json:"mode,omitempty"`
	History      []HistoryMessage `json:"history,omitempty"`
}

// chatResponse is the JSON body returned by POST /api/chat.
type chatResponse struct {
	Artifacts []artifact       `json:"artifacts,omitempty"`
	SessionID string           `json:"sessionId"`
	Response  string           `json:"response"`
	ToolCalls []zcode.ToolCall `json:"toolCalls"`
	Error     string           `json:"error,omitempty"`
	Duration  int64            `json:"durationMs,omitempty"`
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

	resp, err := p.runAgentTurn(ctx, settings, req.PluginContext, body, nil)
	if err != nil {
		return sendJSON(sender, 500, map[string]any{"error": err.Error()})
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

	runCtx, cancel := context.WithCancel(ctx)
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

	emit := func(ev any) {
		data, merr := json.Marshal(ev)
		if merr != nil {
			return
		}
		frame := fmt.Sprintf("data: %s\n\n", data)
		if serr := send(&backend.CallResourceResponse{Status: http.StatusOK, Body: []byte(frame)}); serr != nil {
			cancel()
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
					cancel()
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

	resp, err := p.runAgentTurn(runCtx, settings, req.PluginContext, body, func(ev zcode.StreamEvent) {
		if ev.Type != "done" && ev.Type != "error" {
			emit(ev)
		}
	})
	if err != nil {
		emit(zcode.StreamEvent{Type: "error", Error: err.Error()})
		return nil
	}
	kind := "done"
	if resp.Error != "" {
		kind = "error"
	}
	emit(struct {
		zcode.StreamEvent
		Artifacts []artifact `json:"artifacts,omitempty"`
	}{zcode.StreamEvent{Type: kind, Response: resp.Response, Duration: resp.Duration, Error: resp.Error}, resp.Artifacts})
	return nil
}

var errAgentIdle = errors.New("agent idle timeout")

// SSE heartbeats do not count as progress. A separate hard deadline prevents
// infinite tool loops even if the agent keeps sending progress.
func watchProgress(ctx context.Context, idle time.Duration) (context.Context, func(), context.CancelFunc) {
	run, cancel := context.WithCancelCause(ctx)
	progress := make(chan struct{}, 1)
	go func() {
		timer := time.NewTimer(idle)
		defer timer.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-timer.C:
				cancel(errAgentIdle)
				return
			case <-progress:
				timer.Reset(idle)
			}
		}
	}()
	return run, func() {
		select {
		case progress <- struct{}{}:
		default:
		}
	}, func() { cancel(nil) }
}

func (p *Plugin) runAgentTurn(ctx context.Context, settings AppSettings, pc backend.PluginContext, body chatRequest, emit func(zcode.StreamEvent)) (resp chatResponse, err error) {
	mode, model := body.Mode, body.Model
	if mode == "" {
		mode = settings.Mode
	}
	if model == "" {
		model = settings.Model
	}
	hard, stop := context.WithTimeout(ctx, time.Duration(settings.AgentTimeoutSeconds)*time.Second)
	defer stop()
	run, progress, cancel := watchProgress(hard, time.Duration(settings.AgentIdleTimeoutSeconds)*time.Second)
	defer cancel()
	stage := "启动 ZCode"
	defer func() {
		if err == nil {
			return
		}
		switch {
		case errors.Is(context.Cause(run), errAgentIdle):
			err = fmt.Errorf("%s时连续 %d 秒无进展，请检查模型连接、额度和工具响应（agentIdleTimeoutSeconds）", stage, settings.AgentIdleTimeoutSeconds)
		case ctx.Err() != nil:
			err = ctx.Err()
		case errors.Is(hard.Err(), context.DeadlineExceeded):
			err = fmt.Errorf("本轮已达到 %d 秒上限（%s），请缩小查询范围或调整 agentTimeoutSeconds", settings.AgentTimeoutSeconds, stage)
		}
		debugLogf("turn failed: stage=%s cause=%v", stage, context.Cause(run))
	}()
	workspace := workspacePath(settings)
	if !filepath.IsAbs(workspace) {
		return resp, fmt.Errorf("workspacePath 必须为绝对路径")
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return resp, fmt.Errorf("无法创建工作目录: %w", err)
	}
	output, outputErr := newOutput(settings, pc)
	if outputErr != nil && (body.SaveMarkdown || output.owner != "") {
		return resp, fmt.Errorf("无法创建 output 目录: %w", outputErr)
	}
	if outputErr == nil {
		defer func() { _ = os.Remove(output.path()) }() // only succeeds for empty directories
	}
	env, cleanup, err := buildCLIEnv(settings, model)
	if err != nil {
		return resp, err
	}
	defer cleanup()
	prompt := buildPrompt(body.Prompt, body.History)
	if outputErr == nil {
		env = replaceEnv(env, "ZCODE_OUTPUT_DIR", output.path())
		prompt = fmt.Sprintf("文件交付规则：仅在用户要求生成或导出文件时，将最终文件直接写入已创建的目录 %s，不要建子目录，不要输出本地链接。插件会自动提供下载。不要写入凭据。\n%s", output.path(), prompt)
	}
	if settings.GcxEnabled {
		prompt = "使用 gcx 时，列出看板优先用 gcx_api /api/search?type=dash-db 或 dashboards list --jq '[.items[] | {uid:.metadata.name,title:.spec.title}]'。先过滤再返回，避免重复调用；参数不确定先用 gcx_help，相同错误不要反复重试。\n" + prompt
	}
	cli, err := zcode.Start(run, zcode.StartOptions{CmdPath: settings.ZCodeCLIPath, Args: settings.ZCodeArgs, Env: env, Dir: workspace})
	if err != nil {
		return resp, err
	}
	defer cli.Close()
	stage = "创建会话"
	providerID, modelID := resolveProviderModel(settings, model)
	sess, err := cli.CreateSession(run, zcode.SessionCreateParams{
		Workspace:    zcode.WorkspaceRef{WorkspacePath: workspace, WorkspaceKey: workspace},
		Mode:         mode,
		Model:        &zcode.ModelSelection{ProviderID: providerID, ModelID: modelID, Options: &zcode.ModelSelectionOptions{ReasoningLevel: "disabled"}},
		ThoughtLevel: "disabled",
		MCPServers:   toZCodeMCPServers(settings.MCPServers),
	})
	if err != nil {
		return resp, err
	}
	debugLogf("CreateSession ok: sessionId=%q model=%s gcx=%t", sess.SessionID, modelID, settings.GcxEnabled)
	stage = "等待模型或工具"
	progress()
	sess.OnProgress = progress
	res, err := sess.RunTurnWithEvents(run, prompt, emit)
	if err != nil {
		return resp, err
	}
	resp = chatResponse{SessionID: sess.SessionID, Response: res.Response, ToolCalls: res.ToolCalls, Error: res.Error, Duration: res.Duration}
	if strings.Contains(resp.Error, "余额不足") || strings.Contains(resp.Error, "无可用资源包") {
		resp.Error = "模型服务额度不足，请检查所选模型的余额或资源包。"
	}
	if resp.Error == "" && outputErr == nil {
		var md string
		if body.SaveMarkdown {
			md = resp.Response
		}
		resp.Artifacts, err = output.collect(md)
		if err != nil {
			resp.Error = "回答已生成，读取 output 产物失败：" + err.Error()
		}
	}
	debugLogf("turn finished: sessionId=%q duration=%dms tools=%d files=%d failed=%t", sess.SessionID, res.Duration, len(res.ToolCalls), len(resp.Artifacts), resp.Error != "")
	return resp, nil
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
func buildCLIEnv(settings AppSettings, model string) ([]string, func(), error) {
	builtinPath, personalPath, err := writeProviderConfig(settings, model)
	if err != nil {
		return nil, nil, fmt.Errorf("generate zcode provider config: %w", err)
	}

	// ZCode agent-server resolves its SQLite session DB via os.homedir() at
	// $HOME/.zcode/cli/db/db.sqlite and exits at startup if that path isn't
	// writable. The plugin backend runs as the grafana user whose HOME
	// (/usr/share/grafana) is read-only, so redirect HOME to a writable temp dir.
	cleanup := func() { _ = os.RemoveAll(filepath.Dir(builtinPath)) }
	homeDir := filepath.Join(os.TempDir(), "zcode-home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("create zcode home dir: %w", err)
	}

	// Materialize user-configured skills into $HOME/.zcode/skills so the
	// agent-server discovers them at startup (ZCode scans that dir by default).
	if err := skill.WriteAll(settings.Skills, homeDir); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("write skills: %w", err)
	}

	env := replaceEnv(os.Environ(), "HOME", homeDir)
	// Grafana 13 launches plugin backends with a minimal environment that has
	// no PATH (verified: the backend process gets ~10 controlled variables).
	// Without PATH every shell the agent spawns — MCP wrapper scripts, exec
	// tools — cannot even find dirname. Restore the standard Alpine PATH for
	// the agent process tree when the plugin process did not inherit one.
	if os.Getenv("PATH") == "" {
		env = append(env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	// Bound transient network retries independently of the turn timeouts.
	env = append(env,
		"ZCODE_MODEL_RETRY_MAX_RETRIES=5",
		"ZCODE_MODEL_RETRY_MAX_DELAY_MS=15000",
	)
	// gcx reads its Grafana connection from the environment. It is also set on
	// the MCP server entry, and repeated here so the stdio child inherits it
	// even if the agent does not forward per-server env.
	if settings.GcxEnabled {
		env = replaceEnv(env, "GCX_PATH", filepath.Join(filepath.Dir(settings.GcxPath), "gcx"))
		env = replaceEnv(env, "GRAFANA_SERVER", grafanaLocalURL)
		env = replaceEnv(env, "GRAFANA_ORG_ID", settings.GcxOrgId)
		if settings.gcxToken != "" {
			env = replaceEnv(env, "GRAFANA_TOKEN", settings.gcxToken)
		}
	}
	return append(env,
		zcodeBuiltinProviderConfigFileEnv+"="+builtinPath,
		zcodePersonalProviderConfigFileEnv+"="+personalPath,
	), cleanup, nil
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
