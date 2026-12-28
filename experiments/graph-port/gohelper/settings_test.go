// The request settings dump writes into the manifest (REQ-04) are checked here
// against the requests the real providers in internal/ai put on the wire.
package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
)

// settingsProviders is the REQ-04 table: temperature and store are "null" where
// the provider does not send the field.
var settingsProviders = []struct {
	provider, maxTokensEnv string
	temperature, store     string
	timeoutMs              int64 // with AI_PER_CALL_TIMEOUT_MS=90000
}{
	{"openai", "OPENAI_MAX_TOKENS", "null", "false", 60000},
	{"anthropic", "ANTHROPIC_MAX_TOKENS", "null", "null", 90000},
	{"gemini", "GEMINI_MAX_TOKENS", "0.1", "null", 90000},
}

// TestSettings_MatchWireRequest covers REQ-04 / S-06: the settings of the
// manifest are those of the requests Go makes under the same environment.
func TestSettings_MatchWireRequest(t *testing.T) {
	for _, want := range settingsProviders {
		t.Run(want.provider, func(t *testing.T) {
			s := newSettingsRun(t)
			env := s.env(want.provider, want.maxTokensEnv+"=1234", "AI_PER_CALL_TIMEOUT_MS=90000")
			dir, m := s.dump(t, env)
			settings := m.Settings

			keys := []string{"max_output_tokens", "store", "temperature", "timeout_ms"}
			if got := slices.Sorted(maps.Keys(settings)); !slices.Equal(got, keys) {
				t.Fatalf("manifest.json settings has the fields %q, want %q", got, keys)
			}
			if got := string(settings["max_output_tokens"]); got != "1234" {
				t.Errorf("settings.max_output_tokens = %s, want 1234", got)
			}
			if got := string(settings["temperature"]); !sameFloat32(got, want.temperature) {
				t.Errorf("settings.temperature = %s, want %s", got, want.temperature)
			}
			if got := string(settings["store"]); got != want.store {
				t.Errorf("settings.store = %s, want %s", got, want.store)
			}
			if got := decodeInt(t, settings["timeout_ms"]); got != want.timeoutMs {
				t.Errorf("settings.timeout_ms = %d, want %d", got, want.timeoutMs)
			}
			// The openai HTTP client has its own limit, which wins when shorter.
			if want.provider == "openai" {
				if got, limit := decodeInt(t, settings["timeout_ms"]), ai.OpenAIHTTPTimeout.Milliseconds(); got != min(limit, 90000) {
					t.Errorf("settings.timeout_ms = %d, want the client limit %d", got, limit)
				}
			}

			checkWire(t, env, dir, m)
		})
	}

	// The configured time limit, its default and the openai client limit.
	for _, tt := range []struct {
		name, provider string
		env            []string
		want           int64
	}{
		{"openai shorter than the client limit", "openai", []string{"AI_PER_CALL_TIMEOUT_MS=30000"}, 30000},
		{"openai default", "openai", nil, 60000},
		{"anthropic default", "anthropic", nil, 120000},
		{"gemini not positive", "gemini", []string{"AI_PER_CALL_TIMEOUT_MS=0"}, 120000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSettingsRun(t)
			_, m := s.dump(t, s.env(tt.provider, tt.env...))
			raw, ok := m.Settings["timeout_ms"]
			if !ok {
				t.Fatal("manifest.json has no settings.timeout_ms")
			}
			if got := decodeInt(t, raw); got != tt.want {
				t.Errorf("settings.timeout_ms = %d, want %d", got, tt.want)
			}
		})
	}
}

// settingsManifest holds the manifest fields this test reads.
type settingsManifest struct {
	Settings map[string]json.RawMessage `json:"settings"`
	Cases    []struct {
		Prompts []struct {
			Lane  string `json:"lane"`
			Model string `json:"model"`
			File  string `json:"file"`
		} `json:"prompts"`
	} `json:"cases"`
}

// settingsRun is one working directory with the dump fixture.
type settingsRun struct{ root, work string }

func newSettingsRun(t *testing.T) settingsRun {
	t.Helper()
	root := t.TempDir()
	s := settingsRun{root: root, work: filepath.Join(root, "work")}
	writeTree(t, s.work, dumpFixture())
	return s
}

// env is the whole environment of a dump and of the provider it is compared
// with. It holds no key.
func (s settingsRun) env(provider string, extra ...string) []string {
	return append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + s.root,
		"AI_PROVIDER=" + provider,
	}, extra...)
}

// dump runs the built helper and returns the prompt directory and its manifest.
func (s settingsRun) dump(t *testing.T, env []string) (string, settingsManifest) {
	t.Helper()
	dir := filepath.Join(s.root, "prompts")
	if run := runHelper(t, s.work, env, "dump", dir); run.code != 0 {
		t.Fatalf("dump: exit code %d, want 0; stderr: %s", run.code, run.stderr)
	}
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m settingsManifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	if m.Settings == nil {
		t.Fatal("manifest.json has no settings")
	}
	return dir, m
}

// wireRequest is one request a provider made.
type wireRequest struct {
	path string
	body []byte
}

// checkWire loads the config from env, sends every prompt of the first case with
// the real provider and compares each request with the manifest. The review
// sets only the model of a request; the rest comes from the provider.
func checkWire(t *testing.T, env []string, dir string, m settingsManifest) {
	t.Helper()
	setEnvironment(t, append(slices.Clone(env), "AI_PROVIDER_KEY="+testKey))
	cfg, err := config.LoadForEval()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	name := string(cfg.AIProvider)
	reply, err := os.ReadFile(filepath.Join(repliesDir, name, "single-text"+responseSuffix))
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan wireRequest, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests <- wireRequest{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(server.Close)
	provider := configuredProvider(t, cfg, server)

	if len(m.Cases) == 0 || len(m.Cases[0].Prompts) != len(enabledLanes) {
		t.Fatalf("fixture: the manifest does not hold a prompt for each of %q", enabledLanes)
	}
	for _, p := range m.Cases[0].Prompts {
		prompt, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p.File)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.Generate(t.Context(), string(prompt), ai.GenerateOptions{Model: p.Model}); err != nil {
			t.Fatalf("lane %s: %v", p.Lane, err)
		}
		if n := len(requests); n != 1 {
			t.Fatalf("lane %s: the server got %d requests, want 1", p.Lane, n)
		}
		checkRequest(t, name, p.Model, <-requests, m.Settings)
	}
}

// configuredProvider builds the real provider cfg selects, pointed at server.
func configuredProvider(t *testing.T, cfg config.Config, server *httptest.Server) ai.Provider {
	t.Helper()
	settings := cfg.Providers[cfg.AIProvider]
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)
	switch cfg.AIProvider {
	case config.ProviderOpenAI:
		return ai.NewOpenAIProvider(testKey, settings, log,
			ai.WithOpenAIBaseURL(server.URL+"/v1/responses"), ai.WithOpenAIHTTPClient(server.Client()))
	case config.ProviderAnthropic:
		return ai.NewAnthropicProvider(testKey, settings, log,
			ai.WithAnthropicBaseURL(server.URL), ai.WithAnthropicHTTPClient(server.Client()))
	case config.ProviderGemini:
		provider, err := ai.NewGeminiProvider(t.Context(), testKey, settings, log,
			ai.WithGeminiBaseURL(server.URL), ai.WithGeminiHTTPClient(server.Client()))
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	t.Fatalf("no provider named %q", cfg.AIProvider)
	return nil
}

// checkRequest compares the model, the output token limit, the temperature and
// store of one request with the manifest. A null setting means no field.
func checkRequest(t *testing.T, provider, model string, r wireRequest, settings map[string]json.RawMessage) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatalf("request body: %v", err)
	}
	fields, maxTokensField := body, "max_output_tokens"
	switch provider {
	case "anthropic":
		maxTokensField = "max_tokens"
	case "gemini":
		maxTokensField = "maxOutputTokens"
		fields = nil
		if err := json.Unmarshal(body["generationConfig"], &fields); err != nil {
			t.Fatalf("generationConfig: %v", err)
		}
	}
	// gemini names the model in the path, the others in the body.
	if provider == "gemini" {
		if !strings.HasSuffix(r.path, "/models/"+model+":generateContent") {
			t.Errorf("request path = %s, want the model %q", r.path, model)
		}
	} else if got := string(body["model"]); got != `"`+model+`"` {
		t.Errorf("request model = %s, want %q", got, model)
	}

	for _, field := range []struct{ setting, wire string }{
		{"max_output_tokens", maxTokensField},
		{"temperature", "temperature"},
		{"store", "store"},
	} {
		want := string(settings[field.setting])
		got, sent := fields[field.wire]
		switch {
		case want == "null":
			if sent {
				t.Errorf("the request sends %s = %s, settings.%s is null", field.wire, got, field.setting)
			}
		case !sent:
			t.Errorf("the request has no %s, settings.%s = %s", field.wire, field.setting, want)
		case field.setting == "temperature":
			if !sameFloat32(string(got), want) {
				t.Errorf("the request sends temperature %s, settings.temperature = %s", got, want)
			}
		case string(got) != want:
			t.Errorf("the request sends %s = %s, settings.%s = %s", field.wire, got, field.setting, want)
		}
	}
}

// sameFloat32 compares two JSON values, numbers as float32: Go sends the gemini
// temperature as one.
func sameFloat32(a, b string) bool {
	if a == "null" || b == "null" {
		return a == b
	}
	var x, y float32
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && x == y
}

func decodeInt(t *testing.T, raw json.RawMessage) int64 {
	t.Helper()
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		t.Fatalf("%s is not an integer: %v", raw, err)
	}
	return n
}
