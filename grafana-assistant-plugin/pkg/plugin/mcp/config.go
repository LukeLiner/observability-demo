// Package mcp models MCP server configuration in the exact shape the ZCode
// protocol expects on `session/create` (mcpServers field), and provides the
// recommended Grafana/observability defaults.
package mcp

// EnvEntry is a single name/value pair. ZCode's protocol MCP schema uses
// { name, value } entries (zcodeProtocolMcpEntrySchema).
type EnvEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Server is a single MCP server. It mirrors the ZCode protocol
// `zcodeProtocolMcpServerSchema` union:
//
//   - stdio: { name, command, args, env }
//   - http/sse: { name, type: "http"|"sse", url, headers, oauth? }
type Server struct {
	Name          string     `json:"name"`
	Type          string     `json:"type,omitempty"` // "stdio" (default) | "http" | "sse"
	Command       string     `json:"command,omitempty"`
	Args          []string   `json:"args,omitempty"`
	Env           []EnvEntry `json:"env,omitempty"`
	URL           string     `json:"url,omitempty"`
	Headers       []EnvEntry `json:"headers,omitempty"`
	Isolation     string     `json:"isolation,omitempty"` // "session" | "workspace"
	ProtocolVersion string   `json:"protocolVersion,omitempty"`
	TimeoutMs     int        `json:"timeoutMs,omitempty"`
}

// UpsertEnv sets/overwrites an env entry by name and returns the new slice.
func UpsertEnv(env []EnvEntry, name, value string) []EnvEntry {
	for i := range env {
		if env[i].Name == name {
			env[i].Value = value
			return env
		}
	}
	return append(env, EnvEntry{Name: name, Value: value})
}

// GrafanaServer builds the Grafana official MCP server (grafana/mcp-grafana)
// wired over stdio. It provides dashboards, datasources, Prometheus/Loki/Tempo
// querying and incident management tools to the agent.
func GrafanaServer(grafanaURL, serviceAccountToken string) Server {
	env := []EnvEntry{
		{Name: "GRAFANA_URL", Value: grafanaURL},
	}
	if serviceAccountToken != "" {
		env = append(env, EnvEntry{Name: "GRAFANA_SERVICE_ACCOUNT_TOKEN", Value: serviceAccountToken})
	}
	return Server{
		Name:    "grafana",
		Type:    "stdio",
		Command: "uvx",
		Args:    []string{"mcp-grafana"},
		Env:     env,
	}
}

// DefaultServers returns the recommended default set: the Grafana official MCP
// server. Placeholder values are left empty and must be supplied via settings
// or provisioning.
func DefaultServers() []Server {
	return []Server{
		GrafanaServer("", ""),
	}
}

// GCX server defaults. The wrapper is a stdio MCP server exposing the Grafana
// CLI (gcx) as read-only tools; see deploy/gcx-mcp.cjs.
const (
	GrafanaServerName    = "grafana"
	GCXServerName        = "gcx"
	DefaultGCXCommand    = "/var/lib/grafana/zcode/gcx-mcp"
	DefaultGrafanaSSEURL = "http://localhost:8000/sse"
)

// GrafanaSSEServer builds the official Grafana MCP server entry wired to the
// mcp-grafana sidecar over SSE. It is (re-)registered by the grafanaMcpEnabled
// switch when the server list has no grafana entry.
func GrafanaSSEServer(url string) Server {
	return Server{
		Name: GrafanaServerName,
		Type: "sse",
		URL:  url,
	}
}

// GCXServer builds the gcx stdio MCP server entry. Connection details
// (GRAFANA_SERVER / GRAFANA_ORG_ID / GRAFANA_TOKEN / GCX_PATH) are merged in by
// the plugin settings loader because the token must never appear in plugin JSON.
func GCXServer(command string) Server {
	return Server{
		Name:    GCXServerName,
		Type:    "stdio",
		Command: command,
	}
}
