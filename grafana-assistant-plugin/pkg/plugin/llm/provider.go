// Package llm models the pluggable, OpenAI-compatible LLM backend selection.
// The Grafana Assistant backend holds provider credentials and forwards the
// chosen model to the ZCode agent on session/create (via modelSelection).
package llm

// ProviderConfig is an OpenAI-compatible model backend. GLM, OpenAI and
// self-hosted (vLLM/Ollama/OpenWebUI) endpoints are all addressable through
// this single shape.
type ProviderConfig struct {
	// Provider is a free-form label: "openai" | "glm" | "custom" | ...
	Provider string `json:"provider"`

	// BaseURL is the OpenAI-compatible base endpoint (e.g.
	// https://open.bigmodel.cn/api/paas/v4 or http://localhost:11434/v1).
	BaseURL string `json:"baseUrl"`

	// Model is the default model id (e.g. "glm-4-plus", "gpt-4o").
	Model string `json:"model"`

	// APIKey is the secret key. Populated from DecryptedSecureJSONData at
	// runtime, never from JSONData.
	APIKey string `json:"-"`
}

// DefaultProviderConfig returns a GLM-oriented default.
func DefaultProviderConfig() ProviderConfig {
	return ProviderConfig{
		Provider: "glm",
		BaseURL:  "https://open.bigmodel.cn/api/paas/v4",
		Model:    "glm-4-plus",
	}
}
