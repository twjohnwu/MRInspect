package mcpserver

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	envProjectID       = "MRI_MCP_PROJECT_ID"
	envRAGRef          = "MRI_MCP_RAG_REF"
	envAllowedProjects = "MRI_MCP_ALLOWED_PROJECTS"
	envBotUserIDs      = "MRI_MCP_BOT_USER_IDS"

	defaultRAGRef = "main"
)

// Config holds the startup settings of the `mrinspect mcp` subcommand.
type Config struct {
	// ProjectID is the startup project; empty means no startup project.
	ProjectID string
	// RAGRef is the ref used for the startup project's RAG artifact source.
	RAGRef string
	// AllowedProjects is the project allowlist; nil means no restriction.
	AllowedProjects []string
	// BotUserIDs are the user IDs whose notes count as review notes.
	BotUserIDs []int
}

// LoadConfig reads and validates the MCP settings through lookupEnv, so a
// variable that is unset differs from one set to the empty string. When
// MRI_MCP_BOT_USER_IDS is unset it asks lookupTokenUser once for the token
// owner's ID. The second result carries one Warn per setting that has no
// effect under `mcp`. Error messages name the variable, never its value.
func LoadConfig(lookupEnv func(string) (string, bool), lookupTokenUser func() (int, error)) (Config, []string, error) {
	var cfg Config

	if v, ok := lookupEnv(envProjectID); ok {
		if !isDigits(v) {
			return Config{}, nil, fmt.Errorf("%s must be non-empty and contain only ASCII digits", envProjectID)
		}
		cfg.ProjectID = v
	}

	cfg.RAGRef = defaultRAGRef
	if v, ok := lookupEnv(envRAGRef); ok {
		if v == "" {
			return Config{}, nil, fmt.Errorf("%s must not be empty", envRAGRef)
		}
		cfg.RAGRef = v
	}

	if v, ok := lookupEnv(envAllowedProjects); ok {
		items, err := splitDigitList(v)
		if err != nil {
			return Config{}, nil, fmt.Errorf("%s: %w", envAllowedProjects, err)
		}
		cfg.AllowedProjects = items
	}

	botIDs, err := loadBotUserIDs(lookupEnv, lookupTokenUser)
	if err != nil {
		return Config{}, nil, err
	}
	cfg.BotUserIDs = botIDs

	return cfg, ineffectiveWarns(lookupEnv), nil
}

// loadBotUserIDs parses MRI_MCP_BOT_USER_IDS, or falls back to the token
// owner's ID when the variable is unset.
func loadBotUserIDs(lookupEnv func(string) (string, bool), lookupTokenUser func() (int, error)) ([]int, error) {
	v, ok := lookupEnv(envBotUserIDs)
	if !ok {
		id, err := lookupTokenUser()
		if err != nil {
			return nil, fmt.Errorf("%s is unset and the token user lookup failed: %w", envBotUserIDs, err)
		}
		if id <= 0 {
			return nil, fmt.Errorf("%s is unset and the token user ID is not a positive integer", envBotUserIDs)
		}
		return []int{id}, nil
	}

	items, err := splitDigitList(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envBotUserIDs, err)
	}
	ids := make([]int, 0, len(items))
	for _, item := range items {
		id, err := strconv.Atoi(item)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: every item must be a positive integer", envBotUserIDs)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// ineffectiveWarns returns one Warn per setting that is active but has no
// effect under `mcp`. Activation follows internal/config: the three flags
// count only when exactly "true", the log directory when non-empty.
func ineffectiveWarns(lookupEnv func(string) (string, bool)) []string {
	var warns []string
	for _, name := range []string{"MRI_REVIEW_ENRICHMENT", "MRI_INCREMENTAL_REVIEW", "MRI_REVIEW_DUMP_ENABLED"} {
		if v, _ := lookupEnv(name); v == "true" {
			warns = append(warns, name+" has no effect under the mcp subcommand")
		}
	}
	if v, _ := lookupEnv("MRI_AI_LOG_DIR"); v != "" {
		warns = append(warns, "MRI_AI_LOG_DIR has no effect under the mcp subcommand")
	}
	return warns
}

// splitDigitList splits a comma-separated list whose items are all non-empty
// ASCII digit strings; at least one item is required.
func splitDigitList(s string) ([]string, error) {
	items := strings.Split(s, ",")
	for _, item := range items {
		if !isDigits(item) {
			return nil, errors.New("every item must be non-empty and contain only ASCII digits")
		}
	}
	return items, nil
}

// isDigits reports whether s is non-empty and made of ASCII digits only.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// RegisterRAGSources registers the startup project's RAG artifact source
// once; with no startup project it registers nothing.
func RegisterRAGSources(cfg Config, register func(projectID, ref string)) {
	if cfg.ProjectID == "" {
		return
	}
	register(cfg.ProjectID, cfg.RAGRef)
}
