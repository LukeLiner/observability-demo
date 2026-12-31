package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zicode/grafana-assistant-plugin/pkg/plugin/llm"
)

// ZCode reads these two environment variables to locate its provider registry
// files. Both must be set together (see resolveNodeProviderRuntimePaths in
// ZCode/packages/provider-node). ZCode does NOT honor OPENAI_BASE_URL /
// OPENAI_API_KEY / ZCODE_MODEL — the provider registry is file-driven, which
// was the root cause of the 300s timeout before this fix.
const (
	zcodeBuiltinProviderConfigFileEnv  = "ZCODE_BUILTIN_PROVIDER_CONFIG_FILE"
	zcodePersonalProviderConfigFileEnv = "ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"
)

// writeProviderConfig writes ZCode's two provider config files into a fresh
// temp directory and returns their absolute paths:
//
//   - builtinPath:  an empty but schema-valid ZCode built-in provider release.
//   - personalPath: the personal provider config (provider_config.json,
//     schemaVersion 1) that registers the pluggable OpenAI-compatible backend
//     and selects it as the default model.
//
// These files must exist before the zcode agent-server process starts, since
// the provider registry runtime is initialized at process bootstrap.
func writeProviderConfig(settings AppSettings, model string) (builtinPath, personalPath string, err error) {
	dir, err := os.MkdirTemp("", "zcode-provider-config-")
	if err != nil {
		return "", "", fmt.Errorf("create provider config dir: %w", err)
	}

	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	provider := settings.Provider
	providerID, model := resolveProviderModel(settings, model)

	builtinPath = filepath.Join(dir, "zcode-builtin-provider-config.json")
	personalPath = filepath.Join(dir, "provider_config.json")

	if err := writeJSONFile(builtinPath, builtinProviderConfig()); err != nil {
		return "", "", err
	}
	if err := writeJSONFile(personalPath, personalProviderConfig(providerID, model, provider)); err != nil {
		return "", "", err
	}
	return builtinPath, personalPath, nil
}

// resolveProviderModel derives the effective (providerID, modelID) selection
// from settings plus an optional per-request model override. It is the single
// source of truth for both the provider config files and the session/create
// modelSelection field.
func resolveProviderModel(settings AppSettings, model string) (providerID, modelID string) {
	provider := settings.Provider
	providerID = provider.Provider
	if providerID == "" {
		providerID = "deepseek"
	}
	modelID = model
	if modelID == "" {
		modelID = provider.Model
	}
	if modelID == "" {
		modelID = "deepseek-v4-pro"
	}
	return providerID, modelID
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", filepath.Base(path), err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// builtinProviderConfig returns an empty ZCode built-in provider release
// (schemaVersion 1, revision 0). ZCode requires a built-in config file to be
// present alongside the personal config even when all providers are personal.
func builtinProviderConfig() map[string]any {
	return map[string]any{
		"schemaVersion": 1,
		"revision":      0,
		"config": map[string]any{
			"providerConfigRules": map[string]any{
				"templateRules": []any{},
				"providerRules": []any{},
			},
			"modelConfigRules": map[string]any{
				"modelRules":                []any{},
				"modelApiRules":             []any{},
				"providerSiteRules":         []any{},
				"templateModelRules":        []any{},
				"builtinProviderModelRules": []any{},
			},
		},
	}
}

// personalProviderConfig returns the personal provider config
// (provider_config.json, schemaVersion 1) registering an OpenAI-compatible
// provider (group "standard-personal") with its api key + base URL, the model
// under that provider, and the default model selection.
func personalProviderConfig(providerID, model string, provider llm.ProviderConfig) map[string]any {
	access := map[string]any{"type": "api-key"}
	if provider.APIKey != "" {
		access["apiKey"] = provider.APIKey
	}

	api := map[string]any{"type": "openai-chat-completions"}
	if provider.BaseURL != "" {
		api["baseUrl"] = provider.BaseURL
	}

	return map[string]any{
		"schemaVersion": 1,
		"config": map[string]any{
			"providerConfigRules": map[string]any{
				"providerRules": []any{
					map[string]any{
						"providerId":   providerID,
						"providerName": providerID,
						"enabled":      true,
						"config": map[string]any{
							"group":            "standard-personal",
							"access":           access,
							"api":              api,
							"personalModelIds": []string{model},
							"modelOrder":       []string{model},
						},
					},
				},
			},
			"modelConfigRules": map[string]any{
				"providerModelRules": []any{
					map[string]any{
						"providerId": providerID,
						"modelId":    model,
						"config": map[string]any{
							// A model config must satisfy completeModelConfigDataSchema
							// (enabled + full properties + full optionSpecs) for the
							// resolver to mark it "executable"; otherwise the model is
							// silently dropped from the registry and the session has no
							// model to run (the previous 300s-timeout root cause).
							"enabled": true,
							"properties": map[string]any{
								"requiresMfjsToolSchema": false,
								"contextWindow":          128000,
								"inputFormat": map[string]any{
									"supportsText":  true,
									"supportsImage": false,
									"supportsVideo": false,
									"supportsAudio": false,
									"supportsPdf":   false,
								},
								"outputFormat": map[string]any{
									"supportsText": true,
								},
								"supportsToolCall":              true,
								"supportsJsonSchemaOutput":      true,
								"supportsNativeWebSearch":       false,
								"supportsMidConversationSystem": false,
							},
							"optionSpecs": map[string]any{
								// The "map" values are Restricted-CEL expressions that
								// translate the option value into a request-body patch.
								// DeepSeek is OpenAI-compatible, so maxOutputTokens maps
								// to max_tokens; reasoningLevel is a no-op ({}).
								"maxOutputTokens": map[string]any{
									"max": 8192,
									"map": "{'max_tokens': maxOutputTokens}",
								},
								"reasoningLevel": map[string]any{
									"values": []string{"disabled", "enabled"},
									"map":    "{}",
								},
							},
						},
					},
				},
				"manualProviderModelRules": []any{},
			},
			"defaultModelSelection": map[string]any{
				"providerId": providerID,
				"modelId":    model,
			},
		},
	}
}
