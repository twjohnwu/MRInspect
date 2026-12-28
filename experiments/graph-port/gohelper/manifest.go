package main

import (
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
)

const (
	manifestFormat = 1
	manifestFile   = "manifest.json"
	// defaultPerCallTimeout is the one of internal/ai/retry.go.
	defaultPerCallTimeout = 120 * time.Second
)

// manifest describes a prompt directory.
type manifest struct {
	Format       int              `json:"format"`
	GeneratedAt  string           `json:"generated_at"` // RFC 3339, local time zone
	PromptDate   string           `json:"prompt_date"`  // local date the prompts carry
	Provider     string           `json:"provider"`
	Model        string           `json:"model"`
	LaneOrder    []string         `json:"lane_order"`    // every declared lane
	EnabledLanes []string         `json:"enabled_lanes"` // in declared order
	Settings     manifestSettings `json:"settings"`
	Cases        []manifestCase   `json:"cases"` // in case list order
}

// manifestSettings are the request settings of the provider (REQ-04). A field
// the provider does not send is null.
type manifestSettings struct {
	MaxOutputTokens int      `json:"max_output_tokens"`
	Temperature     *float64 `json:"temperature"`
	TimeoutMs       int64    `json:"timeout_ms"`
	Store           *bool    `json:"store"`
}

// providerSettings adds to the common settings what differs by provider.
var providerSettings = map[config.AIProvider]func(*manifestSettings, config.ProviderConfig){
	// internal/ai/openai.go sends store false, and its HTTP client has its own
	// time limit.
	config.ProviderOpenAI: func(s *manifestSettings, _ config.ProviderConfig) {
		s.Store = new(bool)
		s.TimeoutMs = min(s.TimeoutMs, ai.OpenAIHTTPTimeout.Milliseconds())
	},
	config.ProviderAnthropic: func(*manifestSettings, config.ProviderConfig) {},
	config.ProviderGemini: func(s *manifestSettings, p config.ProviderConfig) {
		s.Temperature = &p.Temperature
	},
}

// requestSettings returns the settings of the requests Go would make under cfg.
// The per call time limit follows internal/ai/retry.go, which exports no way to
// read it: a change there must be copied to gohelper/manifest.go.
func requestSettings(cfg config.Config) manifestSettings {
	provider := cfg.Providers[cfg.AIProvider]
	timeout := time.Duration(cfg.API.PerCallTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultPerCallTimeout
	}
	s := manifestSettings{MaxOutputTokens: provider.MaxTokens, TimeoutMs: timeout.Milliseconds()}
	providerSettings[cfg.AIProvider](&s, provider) // the config loader admits no other name
	return s
}

// manifestCase is one case and its prompts.
type manifestCase struct {
	ID      string           `json:"id"`
	Input   string           `json:"input"`   // the input hash of the state file
	Prompts []manifestPrompt `json:"prompts"` // in the order of enabled_lanes
}

// manifestPrompt is one prompt file.
type manifestPrompt struct {
	Lane   string `json:"lane"`
	Model  string `json:"model"`
	File   string `json:"file"` // relative to the prompt directory
	SHA256 string `json:"sha256"`
}
