package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type AIProvider string

const (
	ProviderAnthropic AIProvider = "anthropic"
	ProviderGemini    AIProvider = "gemini"
	ProviderOpenAI    AIProvider = "openai"
)

type ProviderConfig struct {
	Model       string
	MaxTokens   int
	Temperature float64
}

type ServiceConfig struct {
	Name string
	Type string
}

type ProjectsConfig struct {
	Directory    string
	RegistryFile string
	SharedDir    string
}

type APIConfig struct {
	RetryAttempts    int
	RetryDelayMs     int
	MaxRetryDelayMs  int
	TimeoutMs        int
	PerCallTimeoutMs int
	AILogDir         string
	// DisableSDKRetry turns off the provider SDK's own retries so one attempt
	// sends exactly one HTTP request. Not bound to an environment variable.
	DisableSDKRetry bool
}

type ValidationConfig struct {
	AllowedExtensions []string
	MaxFilesChanged   int
	MaxDiffSizeKB     float64
	AIRetryAttempts   int
}

type ErrorReportingConfig struct {
	Enabled               bool
	PostToMR              bool
	MaxErrorMessageLength int
}

// RAGEmbeddingConfig configures optional indexing and retrieval embeddings.
type RAGEmbeddingConfig struct {
	Enabled  bool
	Provider string
	Key      string
}

// EnrichmentConfig controls the optional tool-calling enrichment round
// (REQ-01).
type EnrichmentConfig struct {
	Enabled     bool
	RemoteState string
	MaxCalls    int
	ResultBytes int
	ToolTimeout time.Duration
}

// IncrementalConfig controls incremental review: a new note per push, with a
// forced full review every FullEvery update rounds (0 = never) (REQ-01).
type IncrementalConfig struct {
	Enabled   bool
	FullEvery int
}

type Config struct {
	AIProvider    AIProvider
	AIProviderKey string
	GitLabToken   string
	GitLabAPIBase string

	Providers map[AIProvider]ProviderConfig

	SelfReflection    bool
	ReviewMode        string
	ReviewDumpEnabled bool

	RAGOnNormativeEviction string
	RAGEmbedding           RAGEmbeddingConfig
	LaneConcurrency        string
	LaneConcurrencySet     bool
	DiffPromptShare        string
	ModelLimits            string

	Service   ServiceConfig
	CrossRepo struct {
		Enabled bool
	}

	Projects   ProjectsConfig
	API        APIConfig
	Validation ValidationConfig

	MetricsFile    string
	LogLevel       string
	ErrorReporting ErrorReportingConfig

	Enrichment  EnrichmentConfig
	Incremental IncrementalConfig
}

func Load() (Config, error) {
	return load(true)
}

// LoadForEval loads only the configuration required by offline evaluation.
// It intentionally skips the GitLab credential requirement because the eval
// path consumes fixture-owned merge request data and never calls GitLab.
func LoadForEval() (Config, error) {
	return load(false)
}

// DefaultValidation returns the validation settings used when no environment
// variable overrides them. It reads no environment.
func DefaultValidation() ValidationConfig {
	return ValidationConfig{
		AllowedExtensions: []string{
			".ts", ".js", ".tsx", ".jsx", ".py", ".go",
			".tf", ".hcl", ".json", ".yaml", ".yml", ".md",
			".sql", ".sh", ".bash", ".env.example",
		},
		MaxFilesChanged: 50,
		MaxDiffSizeKB:   300,
		AIRetryAttempts: 3,
	}
}

func load(requireGitLabToken bool) (Config, error) {
	key := os.Getenv("AI_PROVIDER_KEY")
	if key == "" {
		return Config{}, fmt.Errorf("AI_PROVIDER_KEY environment variable is required")
	}
	token := os.Getenv("GITLAB_TOKEN")
	if requireGitLabToken && token == "" {
		return Config{}, fmt.Errorf("GITLAB_TOKEN environment variable is required")
	}

	provider := AIProvider(strings.ToLower(getEnv("AI_PROVIDER", "openai")))
	if provider != ProviderAnthropic && provider != ProviderGemini && provider != ProviderOpenAI {
		return Config{}, fmt.Errorf("unsupported AI_PROVIDER %q: must be anthropic, gemini, or openai", provider)
	}

	projectsDir := getEnv("PROJECTS_DIR", "./projects")
	laneConcurrency, laneConcurrencySet := os.LookupEnv("MRI_LANE_CONCURRENCY")
	ragEmbedding := LoadRAGEmbedding()

	remoteState := getEnv("MRI_AI_REMOTE_STATE", "disabled")
	if remoteState != "disabled" && remoteState != "enabled" {
		return Config{}, fmt.Errorf("MRI_AI_REMOTE_STATE: invalid value %q (want disabled|enabled)", remoteState)
	}
	maxCalls, err := parseBoundedInt("MRI_ENRICHMENT_MAX_CALLS", 3, 1, 10)
	if err != nil {
		return Config{}, err
	}
	resultBytes, err := parseBoundedInt("MRI_ENRICHMENT_RESULT_BYTES", 8192, 256, 65536)
	if err != nil {
		return Config{}, err
	}
	toolTimeoutMs, err := parseBoundedInt("MRI_ENRICHMENT_TOOL_TIMEOUT_MS", 5000, 1, 60000)
	if err != nil {
		return Config{}, err
	}
	fullEvery, err := parseBoundedInt("MRI_INCREMENTAL_FULL_EVERY", 5, 0, 100)
	if err != nil {
		return Config{}, err
	}

	validation := DefaultValidation()
	validation.MaxFilesChanged = getEnvInt("MAX_FILES_CHANGED", validation.MaxFilesChanged)
	validation.AIRetryAttempts = getEnvInt("AI_RETRY_ATTEMPTS", validation.AIRetryAttempts)

	cfg := Config{
		AIProvider:    provider,
		AIProviderKey: key,
		GitLabToken:   token,
		GitLabAPIBase: getEnv("GITLAB_API_BASE", "https://gitlab.com/api/v4"),

		Providers: map[AIProvider]ProviderConfig{
			ProviderAnthropic: {
				Model:       getEnv("ANTHROPIC_MODEL", "claude-sonnet-5"),
				MaxTokens:   getEnvInt("ANTHROPIC_MAX_TOKENS", 4000),
				Temperature: 0.1,
			},
			ProviderGemini: {
				Model:       getEnv("GEMINI_MODEL", "gemini-3.1-pro-preview"),
				MaxTokens:   getEnvInt("GEMINI_MAX_TOKENS", 8000),
				Temperature: 0.1,
			},
			ProviderOpenAI: {
				Model:       getEnv("OPENAI_MODEL", "gpt-5.6"),
				MaxTokens:   getEnvInt("OPENAI_MAX_TOKENS", 4000),
				Temperature: 0.1,
			},
		},

		SelfReflection:         getEnv("IS_SELF_REFLECTION", "false") == "true",
		ReviewMode:             getEnv("MRI_REVIEW_MODE", "single"),
		ReviewDumpEnabled:      getEnv("MRI_REVIEW_DUMP_ENABLED", "false") == "true",
		RAGOnNormativeEviction: getEnv("MRI_RAG_ON_NORMATIVE_EVICTION", "warn"),
		RAGEmbedding:           ragEmbedding,
		LaneConcurrency:        laneConcurrency,
		LaneConcurrencySet:     laneConcurrencySet,
		DiffPromptShare:        os.Getenv("MRI_DIFF_PROMPT_SHARE"),
		ModelLimits:            os.Getenv("MRI_MODEL_LIMITS"),

		Service: ServiceConfig{
			Name: getEnv("MRI_SERVICE_NAME", "unknown"),
			Type: getEnv("MRI_SERVICE_TYPE", "backend"),
		},

		CrossRepo: struct{ Enabled bool }{
			Enabled: os.Getenv("CI_PIPELINE_SOURCE") == "trigger",
		},

		Projects: ProjectsConfig{
			Directory:    projectsDir,
			RegistryFile: projectsDir + "/registry.yaml",
			SharedDir:    projectsDir + "/_shared",
		},

		API: APIConfig{
			RetryAttempts:    getEnvInt("API_RETRY_ATTEMPTS", 3),
			RetryDelayMs:     getEnvInt("API_RETRY_DELAY_MS", 1000),
			MaxRetryDelayMs:  getEnvInt("API_MAX_RETRY_DELAY_MS", 10000),
			TimeoutMs:        getEnvInt("API_TIMEOUT_MS", 30000),
			PerCallTimeoutMs: getEnvInt("AI_PER_CALL_TIMEOUT_MS", 120000),
			AILogDir:         os.Getenv("MRI_AI_LOG_DIR"),
		},

		Validation: validation,

		MetricsFile: getEnv("AI_REVIEW_METRICS_FILE", "./mrinspect-metrics.json"),
		LogLevel:    getEnv("LOG_LEVEL", "info"),

		ErrorReporting: ErrorReportingConfig{
			Enabled:               true,
			PostToMR:              true,
			MaxErrorMessageLength: 2000,
		},

		Enrichment: EnrichmentConfig{
			Enabled:     getEnv("MRI_REVIEW_ENRICHMENT", "false") == "true",
			RemoteState: remoteState,
			MaxCalls:    maxCalls,
			ResultBytes: resultBytes,
			ToolTimeout: time.Duration(toolTimeoutMs) * time.Millisecond,
		},

		Incremental: IncrementalConfig{
			Enabled:   getEnv("MRI_INCREMENTAL_REVIEW", "false") == "true",
			FullEvery: fullEvery,
		},
	}

	return cfg, nil
}

// LoadForIndex loads only the configuration required by mrinspect index
// (REQ-05). Unlike Load, it must not require review credentials.
func LoadForIndex() (Config, error) {
	projectsDir := getEnv("PROJECTS_DIR", "./projects")
	ragEmbedding := LoadRAGEmbedding()
	if ragEmbedding.Enabled {
		if ragEmbedding.Provider != "openai" && ragEmbedding.Provider != "gemini" {
			return Config{}, fmt.Errorf("MRI_EMBED_PROVIDER must be one of openai or gemini, got %q", ragEmbedding.Provider)
		}
		if ragEmbedding.Key == "" {
			return Config{}, fmt.Errorf("MRI_RAG_EMBED_KEY must not be empty")
		}
	}
	return Config{
		RAGEmbedding: ragEmbedding,
		Service: ServiceConfig{
			Name: getEnv("MRI_SERVICE_NAME", "unknown"),
			Type: getEnv("MRI_SERVICE_TYPE", "backend"),
		},
		Projects: ProjectsConfig{
			Directory:    projectsDir,
			RegistryFile: projectsDir + "/registry.yaml",
			SharedDir:    projectsDir + "/_shared",
		},
	}, nil
}

// LoadRAGEmbedding reads the shared embedding controls without applying a
// command-specific failure policy. Review and eval degrade construction errors;
// LoadForIndex validates the same values for fail-fast indexing.
func LoadRAGEmbedding() RAGEmbeddingConfig {
	enabled, err := strconv.ParseBool(os.Getenv("MRI_RAG_EMBEDDINGS"))
	if err != nil {
		enabled = false
	}
	return RAGEmbeddingConfig{
		Enabled:  enabled,
		Provider: strings.ToLower(strings.TrimSpace(os.Getenv("MRI_EMBED_PROVIDER"))),
		Key:      os.Getenv("MRI_RAG_EMBED_KEY"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// parseBoundedInt reads key from the environment, falling back to def when
// unset. A value that fails to parse as an integer or falls outside
// [lo, hi] is a validation error (REQ-01), not a silent fallback.
func parseBoundedInt(key string, def, lo, hi int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s: invalid value %q (want %d..%d)", key, raw, lo, hi)
	}
	return n, nil
}

// CredentialSecrets lists the credential values the config holds: the GitLab
// token, the AI provider key and the RAG embedding key. Every logger that can
// receive upstream error text redacts them, because that text can echo a
// credential.
func CredentialSecrets(cfg Config) []string {
	return []string{cfg.GitLabToken, cfg.AIProviderKey, cfg.RAGEmbedding.Key}
}
