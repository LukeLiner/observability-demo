package plugin

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/grafana/grafana-plugin-sdk-go/backend"

	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/llm"
	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/mcp"
	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/skill"
)

// AppSettings is the user-facing configuration stored in the plugin's
// provisioning/app settings. JSONData holds non-secret values; secrets are
// merged in from DecryptedSecureJSONData before use.
type AppSettings struct {
	// ZCodeCLIPath is the path to the zcode CLI binary (or the name on PATH).
	// Defaults to "zcode".
	ZCodeCLIPath string `json:"zcodeCliPath"`

	// ZCodeArgs are extra arguments passed to the CLI before the
	// "agent-server" subcommand (e.g. ["--verbose"]).
	ZCodeArgs []string `json:"zcodeArgs"`

	// WorkspacePath is the directory the agent operates in. It maps to the
	// ZCode protocol `workspace.workspacePath` on session/create.
	WorkspacePath string `json:"workspacePath"`

	// Mode is the collaboration mode passed on session/create
	// (plan | build | edit | yolo). Defaults to "yolo" (unattended full-auto:
	// "auto" is reserved/unimplemented and would deny every tool call).
	Mode string `json:"mode"`

	// Model is the optional model identifier forwarded on session/create.
	Model string `json:"model"`

	// Provider is the pluggable LLM backend configuration (OpenAI-compatible).
	Provider llm.ProviderConfig `json:"provider"`

	// MCPServers are the MCP servers injected into each agent session.
	MCPServers []mcp.Server `json:"mcpServers"`

	// Skills are user-configured agent skills, materialized as SKILL.md files
	// under the agent's HOME before each session.
	Skills []skill.Skill `json:"skills"`

	// AgentTimeoutSeconds bounds a single turn. Defaults to 1800.
	AgentTimeoutSeconds int `json:"agentTimeoutSeconds"`
	// AgentIdleTimeoutSeconds limits silence between actual agent events.
	AgentIdleTimeoutSeconds int `json:"agentIdleTimeoutSeconds"`

	// GcxEnabled registers the read-only gcx (Grafana CLI) MCP server on each
	// agent session. Defaults to false. Set gcxEnabled: true in provisioning
	// to enable it; this is the gcx on/off switch.
	GcxEnabled bool `json:"gcxEnabled"`

	// GrafanaMcpEnabled toggles the official Grafana MCP server (the
	// mcp-grafana SSE sidecar) on each agent session. Nil/absent means enabled;
	// provisioning sets grafanaMcpEnabled: false to disable it.
	GrafanaMcpEnabled *bool `json:"grafanaMcpEnabled,omitempty"`

	// GcxPath is the gcx-mcp wrapper started as the stdio MCP server.
	// Defaults to /var/lib/grafana/zcode/gcx-mcp.
	GcxPath string `json:"gcxPath"`

	// GcxOrgId is the Grafana organization gcx operates in. Defaults to "1".
	GcxOrgId string `json:"gcxOrgId"`

	// GcxAllowlist optionally overrides the gcx subcommands gcx_run may execute
	// (read-only verbs are enforced regardless). Empty uses the wrapper default.
	GcxAllowlist []string `json:"gcxAllowlist"`

	// gcxToken is the read-only (Viewer) Grafana service account token taken
	// from secureJsonData.gcxToken (provisioning expands it from the Secret via
	// ${GCX_GRAFANA_TOKEN}). Grafana 13 does not forward the container
	// environment to plugin backend processes, so a process env lookup would
	// always be empty here. Never serialized.
	gcxToken string
}

// grafanaLocalURL is how the grafana container reaches its own API.
const grafanaLocalURL = "http://localhost:3000"

// DefaultSettings returns the plugin defaults, including the recommended
// Grafana official MCP server (grafana/mcp-grafana) pre-wired for
// dashboard/datasource/incident access.
func DefaultSettings() AppSettings {
	return AppSettings{
		ZCodeCLIPath:            "zcode",
		Mode:                    "yolo",
		AgentTimeoutSeconds:     1800,
		AgentIdleTimeoutSeconds: 180,
		GcxPath:                 mcp.DefaultGCXCommand,
		GcxOrgId:                "1",
		Provider:                llm.DefaultProviderConfig(),
		MCPServers:              mcp.DefaultServers(),
	}
}

// ParseSettings merges AppInstanceSettings (JSONData + secure JSON) into a
// typed, defaults-applied AppSettings.
func ParseSettings(inst *backend.AppInstanceSettings) (AppSettings, error) {
	s := DefaultSettings()

	if inst == nil {
		return s, nil
	}

	if len(inst.JSONData) > 0 {
		if err := json.Unmarshal(inst.JSONData, &s); err != nil {
			return s, fmt.Errorf("invalid app settings JSONData: %w", err)
		}
	}

	// Merge secrets into the relevant typed fields.
	if sec := inst.DecryptedSecureJSONData; sec != nil {
		if v, ok := sec["providerApiKey"]; ok && v != "" {
			s.Provider.APIKey = v
		}
		if v, ok := sec["grafanaServiceAccountToken"]; ok && v != "" {
			for i := range s.MCPServers {
				if s.MCPServers[i].Name == mcp.GrafanaServerName {
					s.MCPServers[i].Env = mcp.UpsertEnv(s.MCPServers[i].Env,
						"GRAFANA_SERVICE_ACCOUNT_TOKEN", v)
				}
			}
		}
		if v, ok := sec["gcxToken"]; ok && v != "" {
			s.gcxToken = v
		}
	}

	// Normalize.
	if s.ZCodeCLIPath == "" {
		s.ZCodeCLIPath = "zcode"
	}
	if s.Mode == "" {
		s.Mode = "yolo"
	}
	if s.AgentTimeoutSeconds <= 0 {
		s.AgentTimeoutSeconds = 1800
	}
	if s.AgentIdleTimeoutSeconds <= 0 {
		s.AgentIdleTimeoutSeconds = 180
	}
	if len(s.MCPServers) == 0 {
		s.MCPServers = mcp.DefaultServers()
	}
	if s.GcxPath == "" {
		s.GcxPath = mcp.DefaultGCXCommand
	}
	if s.GcxOrgId == "" {
		s.GcxOrgId = "1"
	}
	// gcx's token (already merged from secureJsonData) is injected into the gcx
	// MCP server config; it never appears in plain plugin JSON.
	if s.GcxEnabled {
		hasGCX := false
		for _, srv := range s.MCPServers {
			if srv.Name == mcp.GCXServerName {
				hasGCX = true
			}
		}
		if !hasGCX {
			s.MCPServers = append(s.MCPServers, mcp.GCXServer(s.GcxPath))
		}
		for i := range s.MCPServers {
			if s.MCPServers[i].Name != mcp.GCXServerName {
				continue
			}
			env := s.MCPServers[i].Env
			env = mcp.UpsertEnv(env, "GCX_PATH", filepath.Join(filepath.Dir(s.GcxPath), "gcx"))
			env = mcp.UpsertEnv(env, "GRAFANA_SERVER", grafanaLocalURL)
			env = mcp.UpsertEnv(env, "GRAFANA_ORG_ID", s.GcxOrgId)
			if s.gcxToken != "" {
				env = mcp.UpsertEnv(env, "GRAFANA_TOKEN", s.gcxToken)
			}
			if len(s.GcxAllowlist) > 0 {
				if raw, err := json.Marshal(s.GcxAllowlist); err == nil {
					env = mcp.UpsertEnv(env, "GCX_ALLOWLIST", string(raw))
				}
			}
			s.MCPServers[i].Env = env
		}
	}

	if !s.GcxEnabled {
		kept := s.MCPServers[:0]
		for _, srv := range s.MCPServers {
			if srv.Name != mcp.GCXServerName {
				kept = append(kept, srv)
			}
		}
		s.MCPServers = kept
	}

	// grafanaMcpEnabled is the authoritative on/off switch for the official
	// Grafana MCP server (SSE sidecar), mirroring gcxEnabled for gcx. Applied
	// last so ordering against the defaults/gcx registration does not matter:
	// enabled re-adds a default SSE entry when the list has none (e.g. after a
	// UI save round-trip of a filtered list), disabled removes any entry.
	grafanaMcpEnabled := s.GrafanaMcpEnabled == nil || *s.GrafanaMcpEnabled
	if grafanaMcpEnabled {
		hasGrafana := false
		for _, srv := range s.MCPServers {
			if srv.Name == mcp.GrafanaServerName {
				hasGrafana = true
			}
		}
		if !hasGrafana {
			s.MCPServers = append(s.MCPServers, mcp.GrafanaSSEServer(mcp.DefaultGrafanaSSEURL))
		}
	} else {
		kept := make([]mcp.Server, 0, len(s.MCPServers))
		for _, srv := range s.MCPServers {
			if srv.Name == mcp.GrafanaServerName {
				continue
			}
			kept = append(kept, srv)
		}
		s.MCPServers = kept
	}

	return s, nil
}
