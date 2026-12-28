package plugin

import (
	"encoding/json"
	"fmt"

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

	// AgentTimeoutSeconds bounds a single turn. Defaults to 300.
	AgentTimeoutSeconds int `json:"agentTimeoutSeconds"`
}

// DefaultSettings returns the plugin defaults, including the recommended
// Grafana official MCP server (grafana/mcp-grafana) pre-wired for
// dashboard/datasource/incident access.
func DefaultSettings() AppSettings {
	return AppSettings{
		ZCodeCLIPath: "zcode",
		Mode:         "yolo",
		Provider:     llm.DefaultProviderConfig(),
		MCPServers:   mcp.DefaultServers(),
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
				if s.MCPServers[i].Name == "grafana" {
					s.MCPServers[i].Env = mcp.UpsertEnv(s.MCPServers[i].Env,
						"GRAFANA_SERVICE_ACCOUNT_TOKEN", v)
				}
			}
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
		s.AgentTimeoutSeconds = 300
	}
	if len(s.MCPServers) == 0 {
		s.MCPServers = mcp.DefaultServers()
	}

	return s, nil
}
