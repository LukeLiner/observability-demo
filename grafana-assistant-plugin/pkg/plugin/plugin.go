package plugin

import (
	"context"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// Plugin implements the Grafana backend plugin contract: it serves the
// frontend's resource calls (chat, config, health) and health checks.
type Plugin struct {
	logger log.Logger
}

// New constructs a Plugin.
func New() *Plugin {
	return &Plugin{logger: log.DefaultLogger}
}

// CheckHealth reports plugin health.
func (p *Plugin) CheckHealth(_ context.Context, _ *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	return &backend.CheckHealthResult{
		Status:  backend.HealthStatusOk,
		Message: "Grafana Assistant plugin is running",
	}, nil
}

// CallResource routes frontend resource requests.
func (p *Plugin) CallResource(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	settings, err := ParseSettings(req.PluginContext.AppInstanceSettings)
	if err != nil {
		return sendJSON(sender, 500, map[string]any{"error": err.Error()})
	}

	return p.route(ctx, req, sender, settings)
}

// route dispatches on method + path.
func (p *Plugin) route(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender, settings AppSettings) error {
	path := req.Path
	if path == "" {
		path = req.URL
	}
	path = trimLeadingSlash(path)

	switch {
	case path == "api/health" || path == "health":
		return sendJSON(sender, 200, map[string]any{"status": "ok"})
	case path == "api/config" || path == "config":
		return p.handleConfig(sender, settings)
	case strings.HasPrefix(path, "api/artifacts/"):
		return downloadArtifact(req, sender, settings, strings.TrimPrefix(path, "api/artifacts/"))
	case path == "api/chat/stream" || path == "chat/stream":
		return p.handleChatStream(ctx, req, sender, settings)
	case path == "api/chat" || path == "chat":
		return p.handleChat(ctx, req, sender, settings)
	case path == "api/mcp/tools" || path == "mcp/tools":
		return p.handleMCPTools(sender, settings)
	default:
		return sendJSON(sender, 404, map[string]any{"error": "not found", "path": path})
	}
}
