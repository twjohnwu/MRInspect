package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// REQ-02 / S-04: the tool definitions come from the server itself and need
// no GitLab, AI key or environment variable. The server package reads no
// environment variable; the MRI_* and GEMINI_MODEL settings are blanked
// anyway so a configured shell cannot change the outcome.
func TestToolDefinitions_NoExternalDeps(t *testing.T) {
	for _, k := range []string{"MRI_GITLAB_URL", "MRI_GITLAB_TOKEN", "MRI_AI_PROVIDER", "MRI_API_KEY", "GEMINI_MODEL"} {
		t.Setenv(k, "")
	}

	defs, err := ToolDefinitions(context.Background())
	if err != nil {
		t.Fatalf("ToolDefinitions: %v", err)
	}

	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	want := []string{"list_findings", "review_history", "review_mr"}
	if !slices.Equal(names, want) {
		t.Fatalf("tool names = %v, want %v", names, want)
	}

	for _, d := range defs {
		if d.Description == "" {
			t.Errorf("%s: empty description", d.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(d.InputSchema, &schema); err != nil || schema == nil {
			t.Errorf("%s: input schema is not a JSON object: %v", d.Name, err)
		}
	}
}
