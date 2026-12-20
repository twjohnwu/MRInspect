package mcpserver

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

// LoadConfig is a stub; the second result carries the startup Warns.
func LoadConfig(lookupEnv func(string) (string, bool), lookupTokenUser func() (int, error)) (Config, []string, error) {
	return Config{}, nil, nil
}

// RegisterRAGSources is a stub.
func RegisterRAGSources(cfg Config, register func(projectID, ref string)) {}
