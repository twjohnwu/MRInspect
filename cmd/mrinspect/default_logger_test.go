package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"mrinspect/internal/config"
)

// restoreDefaultSlog puts the process default logger back after a test.
func restoreDefaultSlog(t *testing.T) {
	t.Helper()
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
}

// TestRunMCP_DefaultSlogRedactsConfiguredCredentials runs the mcp path
// in-process (stdin at EOF, so the server returns at once) and then writes a
// record through the process default slog logger, as the project loader and
// the ragwire warnings do.
func TestRunMCP_DefaultSlogRedactsConfiguredCredentials(t *testing.T) {
	restoreDefaultSlog(t)
	t.Chdir(t.TempDir())
	t.Setenv("GITLAB_TOKEN", mcpFakeToken)
	t.Setenv("AI_PROVIDER_KEY", mcpFakeAIKey)
	t.Setenv("MRI_MCP_BOT_USER_IDS", "7")

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	previousStdin := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = previousStdin }()

	ctx, cancel := context.WithTimeout(context.Background(), mcpWait)
	defer cancel()
	var stderr bytes.Buffer
	if code := runMCP(ctx, &stderr); code != 0 {
		t.Fatalf("runMCP exit code = %d, stderr: %s", code, stderr.String())
	}

	stderr.Reset()
	slog.Warn("default logger record " + mcpFakeToken + " and " + mcpFakeAIKey)
	out := stderr.String()
	if out == "" {
		t.Fatal("default slog record did not reach the mcp stderr writer")
	}
	for _, secret := range []string{mcpFakeToken, mcpFakeAIKey} {
		if strings.Contains(out, secret) {
			t.Errorf("credential %q leaked through the default slog logger: %s", secret, out)
		}
	}
	if !strings.Contains(out, "[redacted]") {
		t.Errorf("redaction marker missing: %s", out)
	}
}

func TestInstallDefaultLogger_RoutesDefaultSlogThroughRedactingLogger(t *testing.T) {
	restoreDefaultSlog(t)
	cfg := config.Config{GitLabToken: "fake-gitlab-token-0001", AIProviderKey: "fake-ai-key-0002"}
	var out bytes.Buffer
	log := newCILogger(cfg, &out)
	installDefaultLogger(log)

	slog.Warn("default logger record " + cfg.GitLabToken)
	if strings.Contains(out.String(), cfg.GitLabToken) || !strings.Contains(out.String(), "[redacted]") {
		t.Errorf("default slog output not redacted: %s", out.String())
	}
}
