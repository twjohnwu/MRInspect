package config

import "testing"

// TestCredentialSecrets lists the config fields that hold credentials.
func TestCredentialSecrets(t *testing.T) {
	cfg := Config{GitLabToken: "fake-gitlab-token-0001", AIProviderKey: "fake-ai-key-0002"}
	cfg.RAGEmbedding.Key = "fake-embed-key-0003"
	got := CredentialSecrets(cfg)
	for _, want := range []string{cfg.GitLabToken, cfg.AIProviderKey, cfg.RAGEmbedding.Key} {
		found := false
		for _, s := range got {
			found = found || s == want
		}
		if !found {
			t.Errorf("CredentialSecrets misses %q (got %v)", want, got)
		}
	}
}
