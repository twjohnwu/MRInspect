// The expected results shared with the Python adapters (REQ-04) are checked
// here against what the real providers in internal/ai return.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
)

// repliesDir is read by the Python tests too.
const repliesDir = "../tests/fixtures/provider-replies"

const (
	responseSuffix = ".response.json"
	expectedSuffix = ".expected.json"
	emptyTextCase  = "empty-text-block"
)

// replyCases names the cases S-04 requires of each provider. The Python test
// holds the same list.
var replyCases = []struct {
	provider string
	required []string
}{
	{"openai", []string{"single-text", "no-content", "lone-surrogate", "reasoning-and-two-messages", "non-output-text-content"}},
	{"anthropic", []string{"single-text", "no-content", "lone-surrogate", "thinking-before-text", "second-text-block", emptyTextCase}},
	{"gemini", []string{"single-text", "no-content", "lone-surrogate", "thought-between-texts", "two-candidates"}},
}

// expectedReply holds exactly one of the two: the text the provider returns, or
// a failed request.
type expectedReply struct {
	Text   *string `json:"text"`
	Failed bool    `json:"failed"`
}

func TestProviderReplies_ExpectedMatchesGo(t *testing.T) {
	for _, set := range replyCases {
		t.Run(set.provider, func(t *testing.T) {
			dir := filepath.Join(repliesDir, set.provider)
			responses, err := filepath.Glob(filepath.Join(dir, "*"+responseSuffix))
			if err != nil {
				t.Fatal(err)
			}
			var cases []string
			for _, path := range responses {
				cases = append(cases, strings.TrimSuffix(filepath.Base(path), responseSuffix))
			}
			var missing []string
			for _, name := range set.required {
				if !slices.Contains(cases, name) {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				t.Fatalf("case files missing in %s: %s", dir, strings.Join(missing, ", "))
			}
			expected, err := filepath.Glob(filepath.Join(dir, "*"+expectedSuffix))
			if err != nil {
				t.Fatal(err)
			}
			if len(expected) != len(cases) {
				t.Fatalf("%s holds %d responses and %d expected results", dir, len(cases), len(expected))
			}
			for _, name := range cases {
				t.Run(name, func(t *testing.T) { checkReply(t, set.provider, dir, name) })
			}
		})
	}
}

// checkReply serves one case's response to the real provider and compares what
// it returns with the expected result.
func checkReply(t *testing.T, provider, dir, name string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name+responseSuffix))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name+expectedSuffix))
	if err != nil {
		t.Fatal(err)
	}
	var want expectedReply
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("decode the expected result: %v", err)
	}
	if (want.Text != nil) == want.Failed {
		t.Fatalf("the expected result must hold either text or failed: %s", raw)
	}
	if name == emptyTextCase && (want.Text == nil || *want.Text != "") {
		t.Fatalf("the expected result must be an empty text: %s", raw)
	}

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	got, err := realProvider(t, provider, server).Generate(t.Context(), "prompt", ai.GenerateOptions{})
	if n := requests.Load(); n != 1 {
		t.Fatalf("the server got %d requests, want 1 (error: %v)", n, err)
	}
	switch {
	case want.Failed:
		if err == nil {
			t.Errorf("got text %q, want a failed request", got)
		}
	case err != nil:
		t.Errorf("got error %v, want text %q", err, *want.Text)
	case got != *want.Text:
		t.Errorf("got text %q, want %q", got, *want.Text)
	}
	if name == emptyTextCase {
		checkUnparsable(t, got)
	}
}

// realProvider builds the internal/ai provider with a fake key, pointed at
// server.
func realProvider(t *testing.T, name string, server *httptest.Server) ai.Provider {
	t.Helper()
	cfg := config.ProviderConfig{Model: "fake-model", MaxTokens: 1234, Temperature: 0.1}
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)
	switch name {
	case "openai":
		return ai.NewOpenAIProvider(testKey, cfg, log,
			ai.WithOpenAIBaseURL(server.URL+"/v1/responses"), ai.WithOpenAIHTTPClient(server.Client()))
	case "anthropic":
		return ai.NewAnthropicProvider(testKey, cfg, log,
			ai.WithAnthropicBaseURL(server.URL), ai.WithAnthropicHTTPClient(server.Client()))
	case "gemini":
		provider, err := ai.NewGeminiProvider(t.Context(), testKey, cfg, log,
			ai.WithGeminiBaseURL(server.URL), ai.WithGeminiHTTPClient(server.Client()))
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	t.Fatalf("no provider named %q", name)
	return nil
}

// checkUnparsable asserts that the parse subcommand refuses reply.
func checkUnparsable(t *testing.T, reply string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), helperPath, "parse")
	cmd.Env = []string{}
	cmd.Stdin = strings.NewReader(encodeJSON(t, map[string]string{"lane": "alpha", "reply": reply}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var result struct {
		OK *bool `json:"ok"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode the parse output %q: %v", stdout.String(), err)
	}
	if result.OK == nil || *result.OK {
		t.Errorf("parse of %q printed %s, want ok false", reply, stdout.String())
	}
}
