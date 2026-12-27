package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
	"mrinspect/internal/qualityeval"
)

const (
	// defaultModel is the OpenAI model internal/config falls back to.
	defaultModel = "gpt-5.6"
	// ownModel is the model the gamma lane names for itself.
	ownModel = "gpt-5"

	fixtureFile = "testdata/quality-fixture/alpha.go"
	dateLayout  = "2006-01-02"
)

// The lanes of the fixture in declared order; beta is disabled.
var (
	declaredLanes = []string{"alpha", "beta", "gamma"}
	enabledLanes  = []string{"alpha", "gamma"}
)

// dumpCases are the fixture's cases in case list order. added is a line only
// that case's diff holds, which tells the recorded prompts apart.
var dumpCases = []struct{ id, added string }{
	{id: "case-second-name", added: "secondAdded := 1"},
	{id: "case-first-name", added: "firstAdded := 2"},
}

// dumpManifest holds the manifest fields this test reads. settings is left out:
// REQ-04 is tested with the providers.
type dumpManifest struct {
	Format       int      `json:"format"`
	GeneratedAt  string   `json:"generated_at"`
	PromptDate   string   `json:"prompt_date"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	LaneOrder    []string `json:"lane_order"`
	EnabledLanes []string `json:"enabled_lanes"`
	Cases        []struct {
		ID      string `json:"id"`
		Input   string `json:"input"`
		Prompts []struct {
			Lane   string `json:"lane"`
			Model  string `json:"model"`
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"prompts"`
	} `json:"cases"`
}

// dumpFixture is a working directory the helper and the quality eval both run
// in: a case list, a projects directory and a .env neither of them may read.
func dumpFixture() map[string]string {
	files := map[string]string{
		".env":                         "MRI_SERVICE_NAME=dotenv-service\nOPENAI_MODEL=dotenv-model\n",
		"projects/registry.yaml":       "defaultSystem: demo\nservices:\n  registered-service: other\n",
		"projects/resources.yaml":      "sets: []\n",
		"projects/lanes.yaml":          "lanes:\n" + laneDecl("alpha", true, "") + laneDecl("beta", false, ""),
		"projects/demo/system.yaml":    "name: Demo\ndescription: a demo system\n",
		"projects/demo/lanes.yaml":     "lanes:\n" + laneDecl("gamma", true, ownModel),
		"projects/templates/alpha.md":  "Alpha lane.\n",
		"projects/templates/beta.md":   "Beta lane.\n",
		"projects/templates/gamma.md":  "Gamma lane.\n",
		"projects/other/system.yaml":   "name: Other\ndescription: not the default\n",
		"projects/_shared/general.md":  "Shared rule.\n",
		"projects/demo/conventions.md": "Demo convention.\n",
	}
	var list strings.Builder
	for _, c := range dumpCases {
		list.WriteString("- id: " + c.id + "\n  kind: planted\n  diff: " + c.id + ".diff\n" +
			"  title: change of " + c.id + "\n  description: a fixture change\n" +
			"  regions:\n    - file: " + fixtureFile + "\n      start_line: 11\n      end_line: 11\n")
		files["eval/quality-cases/"+c.id+".diff"] = "diff --git a/" + fixtureFile + " b/" + fixtureFile + "\n" +
			"--- a/" + fixtureFile + "\n+++ b/" + fixtureFile + "\n@@ -10,3 +10,4 @@\n" +
			" first := 1\n+" + c.added + "\n second := 2\n third := 3\n"
	}
	files["eval/quality-cases.yaml"] = list.String()
	return files
}

func laneDecl(id string, enabled bool, model string) string {
	decl := fmt.Sprintf("  - id: %s\n    enabled: %t\n    template: projects/templates/%s.md\n    intent: check %s\n    resources:\n      sets: []\n",
		id, enabled, id, id)
	if model != "" {
		decl += "    model: " + model + "\n"
	}
	return decl
}

// sentPrompt is one request the quality eval made.
type sentPrompt struct{ prompt, model string }

// recordingProvider answers every lane request with a valid reply that has no
// finding, and records the request.
type recordingProvider struct {
	mu   sync.Mutex
	sent []sentPrompt
}

func (p *recordingProvider) Name() string { return "recording" }

func (p *recordingProvider) Generate(_ context.Context, prompt string, opts ai.GenerateOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, sentPrompt{prompt: prompt, model: opts.Model})
	for _, id := range enabledLanes {
		if strings.Contains(prompt, "Current lane ID: "+id+"\n") {
			return "```json\n{\"laneId\":\"" + id + "\",\"findings\":[]}\n```", nil
		}
	}
	return "", errors.New("the prompt names no enabled lane")
}

// find returns the one request of the lane for the case that added the line.
func (p *recordingProvider) find(t *testing.T, added, lane string) sentPrompt {
	t.Helper()
	var found []sentPrompt
	for _, s := range p.sent {
		if strings.Contains(s.prompt, added) && strings.Contains(s.prompt, "Current lane ID: "+lane+"\n") {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the eval sent %d requests of lane %s with %q, want 1", len(found), lane, added)
	}
	return found[0]
}

// evalResult is what qualityeval.Run sent and stored.
type evalResult struct {
	provider *recordingProvider
	model    string
	inputs   map[string]string // case id to the input of its state line
}

// runQualityEval runs the quality eval in multi mode in the current directory,
// with env as the whole process environment and without reading .env.
func runQualityEval(t *testing.T, env []string, statePath string) evalResult {
	t.Helper()
	setEnvironment(t, env)

	cfg, err := config.LoadForEval()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cases, err := qualityeval.LoadCasesWithConfig(&cfg, "eval/quality-cases.yaml", "eval/quality-cases")
	if err != nil {
		t.Fatalf("load cases: %v", err)
	}
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)
	provider := &recordingProvider{}
	pacer := qualityeval.NewPacer(0, time.Now, func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	model := cfg.Providers[cfg.AIProvider].Model
	result, err := qualityeval.Run(t.Context(), qualityeval.RunDeps{
		Review: func(ctx context.Context, c qualityeval.Case, mode string) (qualityeval.ReviewOutcome, error) {
			return qualityeval.ReviewOnce(ctx, qualityeval.ReviewDeps{
				Cfg: &cfg, Provider: provider, ProjectsDir: cfg.Projects.Directory, Pacer: pacer, Logger: log,
			}, c, mode)
		},
		StatePath:   statePath,
		Provider:    string(cfg.AIProvider),
		Model:       model,
		Settings:    qualityeval.SettingsFromConfig(cfg),
		ProjectsDir: cfg.Projects.Directory,
		Runs:        1,
		Now:         time.Now,
		Logger:      log,
	}, cases, []string{"multi"})
	if err != nil {
		t.Fatalf("quality eval: %v", err)
	}
	for _, slot := range result.Slots {
		if !slot.Complete {
			t.Fatalf("fixture: the eval of %s did not complete: %s", slot.CaseID, slot.Reason)
		}
	}

	state, err := os.Open(statePath)
	if err != nil {
		t.Fatalf("open state file: %v", err)
	}
	defer func() { _ = state.Close() }()
	inputs := map[string]string{}
	lines := bufio.NewScanner(state)
	for lines.Scan() {
		var line struct{ Case, Input string }
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatalf("state line: %v", err)
		}
		inputs[line.Case] = line.Input
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read state file: %v", err)
	}
	return evalResult{provider: provider, model: model, inputs: inputs}
}

// setEnvironment makes env the whole process environment until the test ends.
func setEnvironment(t *testing.T, env []string) {
	t.Helper()
	saved := os.Environ()
	set := func(entries []string) {
		os.Clearenv()
		for _, entry := range entries {
			name, value, _ := strings.Cut(entry, "=")
			if err := os.Setenv(name, value); err != nil {
				t.Errorf("set %s: %v", name, err)
			}
		}
	}
	t.Cleanup(func() { set(saved) })
	set(env)
}

// TestDump_PromptsMatchEvalRequests covers REQ-01 / S-01: dump writes, byte for
// byte, the prompts the quality eval sends, with the same input hashes, without
// reading .env, without a key and without a connection.
func TestDump_PromptsMatchEvalRequests(t *testing.T) {
	// A dump and an eval on two sides of midnight put two dates in the prompts;
	// the whole scenario is then done again.
	for attempt := 1; ; attempt++ {
		started := time.Now().Format(dateLayout)
		scenario := runDumpScenario(t)
		if time.Now().Format(dateLayout) == started {
			scenario.check(t, started)
			return
		}
		if attempt == 2 {
			t.Fatal("the date changed during both attempts")
		}
	}
}

// dumpScenario is everything the WHEN steps produced.
type dumpScenario struct {
	root, work, out string
	proxy           *countingProxy
	first           helperRun
	written         map[string]string // the prompt directory after the first run
	eval            evalResult
}

// runDumpScenario runs the first dump and the quality eval it is compared with.
func runDumpScenario(t *testing.T) dumpScenario {
	t.Helper()
	// root holds everything the runs may write, so that all of it can be
	// searched for the key.
	s := dumpScenario{root: t.TempDir(), proxy: newCountingProxy(t)}
	s.work = filepath.Join(s.root, "work")
	writeTree(t, s.work, dumpFixture())
	for _, dir := range []string{"home", "tmp"} {
		if err := os.Mkdir(filepath.Join(s.root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The parent of the prompt directory does not exist yet.
	s.out = filepath.Join(s.root, "out", "nested", "prompts")

	s.first = runHelper(t, s.work, s.childEnv(true), "dump", s.out)
	if s.first.code != 0 {
		t.Fatalf("dump: exit code %d, want 0; stderr: %s", s.first.code, s.first.stderr)
	}
	s.written = readTree(t, s.out)

	t.Chdir(s.work)
	s.eval = runQualityEval(t, s.baseEnv(true), filepath.Join(s.root, "state.jsonl"))
	return s
}

// baseEnv names no provider, no service and no model.
func (s dumpScenario) baseEnv(withKey bool) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(s.root, "home"),
		"TMPDIR=" + filepath.Join(s.root, "tmp"),
	}
	if withKey {
		env = append(env, "AI_PROVIDER_KEY="+testKey)
	}
	return env
}

// childEnv is baseEnv with both proxy variables naming the counting server.
func (s dumpScenario) childEnv(withKey bool) []string {
	return append(s.baseEnv(withKey), "HTTP_PROXY="+s.proxy.url(), "HTTPS_PROXY="+s.proxy.url())
}

// check asserts the THEN clauses, running the failing and the keyless dumps.
func (s dumpScenario) check(t *testing.T, date string) {
	t.Helper()
	runs := []helperRun{s.first}

	s.checkPrompts(t, date)

	for _, existing := range []string{"a filled directory", "an empty directory"} {
		dir := s.out
		if existing == "an empty directory" {
			dir = filepath.Join(s.root, "empty", "prompts")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		before := readTree(t, filepath.Dir(dir))
		run := runHelper(t, s.work, s.childEnv(true), "dump", dir)
		runs = append(runs, run)
		if run.code == 0 {
			t.Errorf("dump onto %s: exit code 0, want non-zero", existing)
		}
		// The parent is compared too: a temporary directory would be left there.
		if after := readTree(t, filepath.Dir(dir)); !maps.Equal(before, after) {
			t.Errorf("dump onto %s changed %q to %q", existing,
				slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
		}
	}

	broken := filepath.Join(s.root, "broken-work")
	files := dumpFixture()
	delete(files, "projects/templates/gamma.md")
	writeTree(t, broken, files)
	brokenParent := filepath.Join(s.root, "broken-out")
	run := runHelper(t, broken, s.childEnv(true), "dump", filepath.Join(brokenParent, "prompts"))
	runs = append(runs, run)
	if run.code == 0 {
		t.Error("dump with a lane template missing: exit code 0, want non-zero")
	}
	if left := readTree(t, brokenParent); len(left) != 0 {
		t.Errorf("dump with a lane template missing left %q", slices.Sorted(maps.Keys(left)))
	}

	keyless := filepath.Join(s.root, "keyless", "prompts")
	run = runHelper(t, s.work, s.childEnv(false), "dump", keyless)
	runs = append(runs, run)
	if run.code != 0 {
		t.Errorf("dump without AI_PROVIDER_KEY: exit code %d, want 0; stderr: %s", run.code, run.stderr)
	}
	if got := readTree(t, keyless); got["manifest.json"] == "" {
		t.Error("dump without AI_PROVIDER_KEY wrote no manifest.json")
	}

	if n := s.proxy.connections(t); n != 0 {
		t.Errorf("the helper made %d connections, want 0", n)
	}
	for i, run := range runs {
		if bytes.Contains(run.stdout, []byte(testKey)) || bytes.Contains(run.stderr, []byte(testKey)) {
			t.Errorf("run %d printed the key", i+1)
		}
	}
	for name, content := range readTree(t, s.root) {
		if strings.Contains(name, testKey) || strings.Contains(content, testKey) {
			t.Errorf("the key is in %s", name)
		}
	}
}

// checkPrompts compares the first dump with what the quality eval sent and stored.
func (s dumpScenario) checkPrompts(t *testing.T, date string) {
	t.Helper()
	wantFiles := []string{"manifest.json"}
	for _, c := range dumpCases {
		wantFiles = append(wantFiles, c.id+"/")
		for _, lane := range enabledLanes {
			wantFiles = append(wantFiles, c.id+"/"+lane+".txt")
		}
	}
	slices.Sort(wantFiles)
	if got := slices.Sorted(maps.Keys(s.written)); !slices.Equal(got, wantFiles) {
		t.Fatalf("dump wrote %q, want %q", got, wantFiles)
	}
	if entries := readTree(t, filepath.Dir(s.out)); len(entries) != len(s.written)+1 {
		t.Errorf("something besides the prompt directory is next to it: %q", slices.Sorted(maps.Keys(entries)))
	}

	var m dumpManifest
	if err := json.Unmarshal([]byte(s.written["manifest.json"]), &m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	if m.Format != 1 {
		t.Errorf("format = %d, want 1", m.Format)
	}
	if _, err := time.Parse(time.RFC3339, m.GeneratedAt); err != nil {
		t.Errorf("generated_at = %q, want an RFC 3339 time", m.GeneratedAt)
	}
	if m.PromptDate != date {
		t.Errorf("prompt_date = %q, want %q", m.PromptDate, date)
	}
	if m.Provider != "openai" || m.Model != defaultModel || s.eval.model != defaultModel {
		t.Errorf("provider = %q, model = %q (eval %q), want openai and %q",
			m.Provider, m.Model, s.eval.model, defaultModel)
	}
	if !slices.Equal(m.LaneOrder, declaredLanes) {
		t.Errorf("lane_order = %q, want %q", m.LaneOrder, declaredLanes)
	}
	if !slices.Equal(m.EnabledLanes, enabledLanes) {
		t.Errorf("enabled_lanes = %q, want %q", m.EnabledLanes, enabledLanes)
	}
	if len(m.Cases) != len(dumpCases) {
		t.Fatalf("the manifest has %d cases, want %d", len(m.Cases), len(dumpCases))
	}
	if len(s.eval.provider.sent) != len(dumpCases)*len(enabledLanes) {
		t.Fatalf("fixture: the eval sent %d requests", len(s.eval.provider.sent))
	}

	for i, c := range dumpCases {
		got := m.Cases[i]
		if got.ID != c.id {
			t.Fatalf("cases[%d].id = %q, want %q", i, got.ID, c.id)
		}
		if want := s.eval.inputs[c.id]; want == "" || got.Input != want {
			t.Errorf("%s: input = %q, the eval stored %q", c.id, got.Input, want)
		}
		if len(got.Prompts) != len(enabledLanes) {
			t.Fatalf("%s: %d prompts, want %d", c.id, len(got.Prompts), len(enabledLanes))
		}
		for j, lane := range enabledLanes {
			entry, file := got.Prompts[j], c.id+"/"+lane+".txt"
			sent := s.eval.provider.find(t, c.added, lane)
			wantModel := defaultModel
			if lane == "gamma" {
				wantModel = ownModel
			}
			if entry.Lane != lane || entry.File != file {
				t.Errorf("%s: prompts[%d] is lane %q in %q, want %q in %q", c.id, j, entry.Lane, entry.File, lane, file)
			}
			if entry.Model != wantModel || sent.model != wantModel {
				t.Errorf("%s: model = %q (eval %q), want %q", file, entry.Model, sent.model, wantModel)
			}
			if s.written[file] != sent.prompt {
				t.Errorf("%s holds %d bytes that differ from the %d bytes the eval sent",
					file, len(s.written[file]), len(sent.prompt))
			}
			sum := sha256.Sum256([]byte(s.written[file]))
			if entry.SHA256 != hex.EncodeToString(sum[:]) {
				t.Errorf("%s: sha256 = %q does not match the file", file, entry.SHA256)
			}
		}
	}
}
