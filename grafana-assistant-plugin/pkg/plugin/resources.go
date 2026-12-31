package plugin

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

// trimLeadingSlash normalizes a resource path.
func trimLeadingSlash(p string) string {
	return strings.TrimPrefix(p, "/")
}

// sendJSON writes a JSON response through the resource sender.
func sendJSON(sender backend.CallResourceResponseSender, status int, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return sender.Send(&backend.CallResourceResponse{
		Status: status,
		Headers: map[string][]string{
			"Content-Type": {"application/json"},
		},
		Body: data,
	})
}

// handleConfig returns the effective (sanitized) configuration.
func (p *Plugin) handleConfig(sender backend.CallResourceResponseSender, settings AppSettings) error {
	// Redact secrets before returning.
	redacted := settings
	redacted.Provider.APIKey = ""
	for i := range redacted.MCPServers {
		for j := range redacted.MCPServers[i].Env {
			// gcx's Viewer token (GRAFANA_TOKEN) must stay hidden as well.
			if strings.Contains(strings.ToUpper(redacted.MCPServers[i].Env[j].Name), "TOKEN") {
				redacted.MCPServers[i].Env[j].Value = ""
			}
		}
	}
	return sendJSON(sender, http.StatusOK, redacted)
}

// knownGrafanaTools is the catalog of tools surfaced by the Grafana official MCP
// server (grafana/mcp-grafana). It is informational: the agent discovers tools
// dynamically at runtime via the MCP connection.
var knownGrafanaTools = []string{
	"list_datasources",
	"get_datasource_by_uid",
	"get_datasource_by_name",
	"query_prometheus",
	"query_loki",
	"query_tempo",
	"search_dashboards",
	"get_dashboard",
	"create_dashboard",
	"update_dashboard",
	"get_alert_rules",
	"get_alert_rule_by_uid",
	"list_incidents",
	"health",
}

// handleMCPTools returns the MCP servers configured and a catalog of expected
// Grafana MCP tools for observability linkage.
func (p *Plugin) handleMCPTools(sender backend.CallResourceResponseSender, settings AppSettings) error {
	names := make([]string, 0, len(settings.MCPServers))
	for _, s := range settings.MCPServers {
		names = append(names, s.Name)
	}
	return sendJSON(sender, http.StatusOK, map[string]any{
		"servers":      names,
		"grafanaTools": knownGrafanaTools,
	})
}
