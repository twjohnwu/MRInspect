package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/config"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/logger"
	"mrinspect/internal/testfake"
)

const (
	redactGitLabToken = "fake-gitlab-token-for-redaction"
	redactAIKey       = "fake-ai-provider-key-for-redaction"
	redactEmbedKey    = "fake-embedding-key-for-redaction"
)

// realStatusError returns the gitlab.StatusError the real client produces when
// the server answers 403 with a body that echoes the token.
func realStatusError(t *testing.T) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden for token "+redactGitLabToken, http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	_, err := gitlab.NewClient(config.Config{GitLabAPIBase: server.URL, GitLabToken: redactGitLabToken},
		logger.NewWithWriter(0, "", &syncBuffer{})).GetMRChanges(context.Background(), "42", "7")
	var se gitlab.StatusError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), redactGitLabToken) {
		t.Fatalf("want a StatusError echoing the token, got %v", err)
	}
	return err
}

// TestReviewMR_LogRedactsCredentials drives the reviewer log lines that print
// upstream error text (single-mode GetMRChanges warning, AI retry reason,
// self-reflection failure) with debug logging and asserts that neither the
// GitLab token nor the AI key reaches the log, while the marker does.
func TestReviewMR_LogRedactsCredentials(t *testing.T) {
	aiErr := errors.New("provider said: invalid key " + redactAIKey)
	for _, tc := range []struct {
		name  string
		mode  string
		setup func(t *testing.T, e *failureEnv)
		want  string // log text that proves the line under test fired
	}{
		{"gitlab changes warning, single", modeSingle, func(t *testing.T, e *failureEnv) {
			e.gl.MRChangesResponses = []testfake.MRChangesResponse{
				{Changes: e.gl.DefaultMRChangesResponse.Changes}, {Err: realStatusError(t)}}
		}, "GetMRChanges failed in single mode"},
		{"gitlab changes warning, reflect", modeReflect, func(t *testing.T, e *failureEnv) {
			e.gl.MRChangesResponses = []testfake.MRChangesResponse{
				{Changes: e.gl.DefaultMRChangesResponse.Changes}, {Err: realStatusError(t)}}
		}, "GetMRChanges failed in single mode"},
		{"ai retry reason, single", modeSingle, func(_ *testing.T, e *failureEnv) {
			e.cfg.Validation.AIRetryAttempts = 2
			e.response = testfake.ProviderResponse{Err: aiErr}
		}, "retrying AI call"},
		{"self-reflection failure, reflect", modeReflect, func(t *testing.T, e *failureEnv) {
			profileDir := filepath.Join(e.cfg.Projects.Directory, "default")
			for path, body := range map[string]string{
				filepath.Join(profileDir, "system.yaml"): "name: default\n",
				e.cfg.Projects.RegistryFile:              "default_system: default\n",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			e.response = testfake.ProviderResponse{Output: fixtureReply}
			e.responses = []testfake.ProviderResponse{{Output: fixtureReply}, {Err: aiErr}}
		}, "self-reflection failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newFailureEnv(t)
			env.cfg.GitLabToken = redactGitLabToken
			env.cfg.AIProviderKey = redactAIKey
			env.cfg.LogLevel = "debug"
			tc.setup(t, env)
			srv, err := New(env.deps())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_, _, _ = srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID, Mode: tc.mode})

			logged := env.log.String()
			if !strings.Contains(logged, tc.want) {
				t.Fatalf("log line %q never fired; log:\n%s", tc.want, logged)
			}
			for _, secret := range []string{redactGitLabToken, redactAIKey} {
				if strings.Contains(logged, secret) {
					t.Errorf("log contains %q:\n%s", secret, logged)
				}
			}
			if !strings.Contains(logged, "[redacted]") {
				t.Errorf("log has no redaction marker:\n%s", logged)
			}
		})
	}
}

// TestCredentialSecrets lists the config fields that hold credentials.
func TestCredentialSecrets(t *testing.T) {
	cfg := config.Config{GitLabToken: redactGitLabToken, AIProviderKey: redactAIKey}
	cfg.RAGEmbedding.Key = redactEmbedKey
	got := CredentialSecrets(cfg)
	for _, want := range []string{redactGitLabToken, redactAIKey, redactEmbedKey} {
		found := false
		for _, s := range got {
			found = found || s == want
		}
		if !found {
			t.Errorf("CredentialSecrets misses %q (got %v)", want, got)
		}
	}
}
