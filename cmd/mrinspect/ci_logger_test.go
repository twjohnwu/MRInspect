package main

import (
	"bytes"
	"strings"
	"testing"

	"mrinspect/internal/config"
)

// TestNewCILogger_RedactsCredentials verifies that the review and eval loggers
// redact the same credentials the mcp logger does.
func TestNewCILogger_RedactsCredentials(t *testing.T) {
	cfg := config.Config{GitLabToken: "fake-gitlab-token-0001", AIProviderKey: "fake-ai-key-0002"}
	cfg.RAGEmbedding.Key = "fake-embed-key-0003"
	var out bytes.Buffer
	log := newCILogger(cfg, &out)
	log.Warnf("lane failed: %s %s %s", cfg.GitLabToken, cfg.AIProviderKey, cfg.RAGEmbedding.Key)
	for _, secret := range config.CredentialSecrets(cfg) {
		if strings.Contains(out.String(), secret) {
			t.Errorf("credential %q leaked: %s", secret, out.String())
		}
	}
	if !strings.Contains(out.String(), "[redacted]") {
		t.Errorf("marker missing: %s", out.String())
	}
}
