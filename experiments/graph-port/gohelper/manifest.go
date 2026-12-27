package main

const (
	manifestFormat = 1
	manifestFile   = "manifest.json"
)

// manifest describes a prompt directory.
type manifest struct {
	Format       int            `json:"format"`
	GeneratedAt  string         `json:"generated_at"` // RFC 3339, local time zone
	PromptDate   string         `json:"prompt_date"`  // local date the prompts carry
	Provider     string         `json:"provider"`
	Model        string         `json:"model"`
	LaneOrder    []string       `json:"lane_order"`    // every declared lane
	EnabledLanes []string       `json:"enabled_lanes"` // in declared order
	Cases        []manifestCase `json:"cases"`         // in case list order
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
