package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	mrerrors "mrinspect/internal/errors"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/testfake"
	"mrinspect/internal/validator"
)

const (
	fixtureProjectID = "42"
	fixtureMRIID     = 7
	fixtureHeadSHA   = "headsha0123456789"
	fixtureModel     = "test-model"

	// The model has a 2000-token window: budget 1600, of which 85% is the diff
	// share (1360 tokens). big.go (~3000 tokens) cannot fit and is dropped,
	// small.go stays.
	fixtureModelLimits = fixtureModel + ":2000"

	fence = "```"
)

// fixtureReply is a valid single-mode reply with one finding. It carries a
// <script> string so S-11 covers the sanitiser.
var fixtureReply = "## Code Review\n" +
	"## Findings\n" +
	"| Severity | File | Issue |\n|---|---|---|\n" +
	"| high | small.go | Nil dereference in handler <script>alert(1)</script> |\n" +
	"## Verdict\n" +
	"Changes requested: fix the nil dereference before merging this change.\n" +
	"MRINSPECT-FINDINGS-JSON\n" +
	fence + "json\n" +
	`{"laneId":"single","findings":[{"title":"Nil dereference in handler","severity":"high","rationale":"The handler dereferences a pointer that may be nil.","file":"small.go","line":3}]}` + "\n" +
	fence

// newFixtureGitLab returns a fake GitLab holding one MR with a big and a small
// file. Writes (PostNote, UpdateNote) are the only mutating methods of the fake.
func newFixtureGitLab() *testfake.FakeGitLabClient {
	small := gitlab.Change{
		OldPath: "small.go", NewPath: "small.go",
		Diff: "@@ -1,2 +1,3 @@\n package a\n+var x = 1\n",
	}
	big := gitlab.Change{
		OldPath: "big.go", NewPath: "big.go",
		Diff: "@@ -1,1 +1,400 @@\n" + strings.Repeat("+var big = \"padding padding padding\"\n", 400),
	}
	return &testfake.FakeGitLabClient{
		DefaultHealthCheckResponse: testfake.HealthCheckResponse{Healthy: true},
		DefaultMergeRequestResponse: testfake.MergeRequestResponse{MergeRequest: gitlab.MergeRequest{
			IID: fixtureMRIID, Title: "Add handler", Description: "adds a handler",
			SHA: fixtureHeadSHA, SourceBranch: "feature", TargetBranch: "main",
		}},
		DefaultMRChangesResponse: testfake.MRChangesResponse{Changes: gitlab.MRChangesResponse{
			Changes: []gitlab.Change{small, big}, SHA: fixtureHeadSHA,
		}},
	}
}

// fixtureConfig is a config whose review-related switches are all in the
// state forceMCPSettings must override; callers adjust it per test.
func fixtureConfig(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Config{
		AIProvider: config.ProviderGemini,
		Providers: map[config.AIProvider]config.ProviderConfig{
			config.ProviderGemini: {Model: fixtureModel, MaxTokens: 100},
		},
		ModelLimits: fixtureModelLimits,
		Service:     config.ServiceConfig{Name: "svc", Type: "backend"},
		Projects: config.ProjectsConfig{ // missing on purpose: legacy template, same on both paths
			Directory:    filepath.Join(dir, "no-projects"),
			RegistryFile: filepath.Join(dir, "no-registry.yaml"),
		},
		Validation: config.ValidationConfig{
			AllowedExtensions: []string{".go"}, MaxFilesChanged: 50, MaxDiffSizeKB: 1024, AIRetryAttempts: 1,
		},
	}
}

// factoryRecorder stands in for Deps.GitLabFor and Deps.ProviderFor and keeps
// the config each factory received.
type factoryRecorder struct {
	gl    *testfake.FakeGitLabClient
	reply string

	mu          sync.Mutex
	glCfgs      []config.Config
	providerCfg []config.Config
	providers   []*testfake.FakeProvider
}

func (f *factoryRecorder) gitLabFor(cfg config.Config, _ *logger.Logger) interfaces.IGitLabClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.glCfgs = append(f.glCfgs, cfg)
	return f.gl
}

func (f *factoryRecorder) providerFor(cfg config.Config, _ *logger.Logger) (ai.Provider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.providerCfg = append(f.providerCfg, cfg)
	p := &testfake.FakeProvider{DefaultResponse: testfake.ProviderResponse{Output: f.reply}}
	f.providers = append(f.providers, p)
	return p, nil
}

// callReviewMR calls review_mr with a short deadline. It returns the raw
// result and, when the call succeeded, the decoded output.
func callReviewMR(t *testing.T, cs *mcp.ClientSession, args map[string]any) (*mcp.CallToolResult, reviewMROutput) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "review_mr", Arguments: args})
	if err != nil {
		t.Fatalf("review_mr: protocol error %v", err)
	}
	var out reviewMROutput
	if !res.IsError {
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatalf("marshal structured content: %v", err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode review_mr output %s: %v", raw, err)
		}
	}
	return res, out
}

// TestReviewMR_ReturnsTextAndFindingsWithoutPosting covers REQ-03 / S-06.
func TestReviewMR_ReturnsTextAndFindingsWithoutPosting(t *testing.T) {
	aiLogDir := t.TempDir()
	cfg := fixtureConfig(t)
	// Every switch is on or non-empty: the server must force them off per call.
	cfg.ReviewMode = "multi"
	cfg.SelfReflection = true
	cfg.Incremental.Enabled = true
	cfg.Enrichment.Enabled = true
	cfg.ReviewDumpEnabled = true
	cfg.API.AILogDir = aiLogDir
	cfg.MetricsFile = filepath.Join(t.TempDir(), "metrics.json")

	rec := &factoryRecorder{gl: newFixtureGitLab(), reply: fixtureReply}
	deps := newTestDeps()
	deps.Cfg = cfg
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)

	// WHEN review_mr is called, mode omitted (no startup project is configured)
	res, out := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})

	// REQ-03 forced settings: both factories get the forceMCPSettings result.
	rec.mu.Lock()
	cfgs := append(append([]config.Config(nil), rec.glCfgs...), rec.providerCfg...)
	glCalls, providerCalls := len(rec.glCfgs), len(rec.providerCfg)
	rec.mu.Unlock()
	if glCalls != 1 || providerCalls != 1 {
		t.Errorf("factories called gitlab=%d provider=%d times, want 1 each", glCalls, providerCalls)
	}
	for i, got := range cfgs {
		if got.ReviewMode != "single" {
			t.Errorf("factory cfg %d: ReviewMode = %q, want single (the tool mode)", i, got.ReviewMode)
		}
		if got.SelfReflection {
			t.Errorf("factory cfg %d: SelfReflection want false", i)
		}
		if got.Incremental.Enabled {
			t.Errorf("factory cfg %d: Incremental.Enabled want false", i)
		}
		if got.Enrichment.Enabled {
			t.Errorf("factory cfg %d: Enrichment.Enabled want false", i)
		}
		if got.ReviewDumpEnabled {
			t.Errorf("factory cfg %d: ReviewDumpEnabled want false", i)
		}
		if got.API.AILogDir != "" {
			t.Errorf("factory cfg %d: API.AILogDir = %q, want empty", i, got.API.AILogDir)
		}
		if got.MetricsFile != "" {
			t.Errorf("factory cfg %d: MetricsFile = %q, want empty", i, got.MetricsFile)
		}
	}
	// The base config is passed through untouched (the server works on copies).
	if deps.Cfg.API.AILogDir != aiLogDir || !deps.Cfg.SelfReflection {
		t.Errorf("base config was modified")
	}
	// No AI log file and no metrics file appear.
	if entries, err := os.ReadDir(aiLogDir); err != nil || len(entries) != 0 {
		t.Errorf("AI log dir not empty after the call: entries=%v err=%v", entries, err)
	}
	if _, err := os.Stat(cfg.MetricsFile); !os.IsNotExist(err) {
		t.Errorf("metrics file written at %s (stat err=%v)", cfg.MetricsFile, err)
	}

	// THEN the result is not a tool error
	if res.IsError {
		t.Fatalf("result is a tool error: %q", resultText(res))
	}
	// AND review_id is non-empty, mode is single, head_sha is the MR head SHA
	if out.ReviewID == "" {
		t.Errorf("review_id is empty")
	}
	if out.Mode != "single" {
		t.Errorf("mode = %q, want single", out.Mode)
	}
	if out.HeadSHA != fixtureHeadSHA {
		t.Errorf("head_sha = %q, want %q", out.HeadSHA, fixtureHeadSHA)
	}
	if out.ProjectID != fixtureProjectID || out.MRIID != fixtureMRIID {
		t.Errorf("project_id/mr_iid = %q/%d, want %s/%d", out.ProjectID, out.MRIID, fixtureProjectID, fixtureMRIID)
	}
	// AND findings.available is true, count is 1, items[0] matches the model reply
	if !out.Findings.Available {
		t.Fatalf("findings.available = false, want true")
	}
	if out.Findings.Count == nil || *out.Findings.Count != 1 {
		t.Errorf("findings.count = %v, want 1", out.Findings.Count)
	}
	if len(out.Findings.Items) != 1 {
		t.Fatalf("findings.items has %d entries, want 1", len(out.Findings.Items))
	}
	item := out.Findings.Items[0]
	if item.Title != "Nil dereference in handler" || item.Severity != "high" || item.File != "small.go" {
		t.Errorf("items[0] = %+v, want title/severity/file from the model reply", item)
	}
	// AND review_text holds none of the machine markers
	for _, marker := range []string{"MRINSPECT-FINDINGS-JSON", "mrinspect:review", "mrinspect:findings"} {
		if strings.Contains(out.ReviewText, marker) {
			t.Errorf("review_text contains %q", marker)
		}
	}
	if out.ReviewText == "" {
		t.Errorf("review_text is empty")
	}
	// AND the fake GitLab saw no PostNote and no UpdateNote (the fake's only
	// mutating methods); ListNotes is read too, but REQ-03 says no note is read.
	if n := rec.gl.PostNoteCallCount(); n != 0 {
		t.Errorf("PostNote calls = %d, want 0", n)
	}
	if n := rec.gl.UpdateNoteCallCount(); n != 0 {
		t.Errorf("UpdateNote calls = %d, want 0", n)
	}
	if n := rec.gl.ListNotesCallCount(); n != 0 {
		t.Errorf("ListNotes calls = %d, want 0 (REQ-03: review does not read MR notes)", n)
	}
}

// TestReviewMR_TextMatchesPostedNoteBody covers REQ-03 / S-11.
func TestReviewMR_TextMatchesPostedNoteBody(t *testing.T) {
	cfg := fixtureConfig(t)
	cfg.ReviewMode = "single"
	cfg.CrossRepo.Enabled = true
	cfg.MetricsFile = filepath.Join(t.TempDir(), "run-metrics.json")

	// GIVEN the same fake GitLab and fake AI reply on both paths.
	// Reviewer.Run reads the target MR from the CI environment.
	t.Setenv("CI_PIPELINE_SOURCE", "")
	t.Setenv("CI_PROJECT_ID", fixtureProjectID)
	t.Setenv("CI_MERGE_REQUEST_IID", "7")
	t.Setenv("AI_PROVIDER_KEY", "test-ai-key")
	t.Setenv("GITLAB_TOKEN", "test-gitlab-token")
	t.Setenv("MRI_PROMPT_BUDGET_FACTOR", "")

	// WHEN Reviewer.Run (non-incremental, diff from the GitLab API) posts the note
	runGL := newFixtureGitLab()
	runProvider := &testfake.FakeProvider{DefaultResponse: testfake.ProviderResponse{Output: fixtureReply}}
	log := logger.New(slog.LevelError, cfg.MetricsFile)
	reviewer.New(cfg, runGL, runProvider,
		diff.NewAPIDiffFetcher(runGL, fixtureProjectID, "7", log),
		project.NewLoader(cfg.Projects), prompt.NewComposer(), validator.New(cfg),
		mrerrors.NewHandler(cfg, log), log,
	).Run(context.Background())
	posts := runGL.PostNoteCalls()
	if len(posts) != 1 {
		t.Fatalf("Run posted %d notes, want 1", len(posts))
	}
	body := posts[0].Body

	// AND review_mr reviews the same input
	mcpGL := newFixtureGitLab()
	rec := &factoryRecorder{gl: mcpGL, reply: fixtureReply}
	deps := newTestDeps()
	deps.Cfg = cfg
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)
	res, out := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})

	// The expected text: the note body minus the first-line marker and minus
	// the trailing newline plus findings block line.
	rest, ok := strings.CutPrefix(body, reviewer.ReviewNoteMarker+"\n")
	if !ok {
		t.Fatalf("posted note does not start with the marker line: %.80q", body)
	}
	cut := strings.LastIndex(rest, "\n")
	if cut < 0 || !strings.HasPrefix(rest[cut+1:], reviewer.FindingsBlockOpen) {
		t.Fatalf("posted note does not end with a findings block line: %.80q", rest[max(cut, 0):])
	}
	want := rest[:cut]
	// The fixture really exercises reduction and sanitising.
	if !strings.Contains(want, "Dropped for diff size budget: big.go") {
		t.Fatalf("fixture did not trigger diff reduction; footer missing from %q", want)
	}
	if !strings.Contains(want, "&lt;script") {
		t.Fatalf("fixture did not exercise the sanitiser; no escaped <script in %q", want)
	}

	// THEN review_text equals that remainder
	if res.IsError {
		t.Fatalf("review_mr is a tool error: %q", resultText(res))
	}
	if out.ReviewText != want {
		t.Errorf("review_text differs from the posted note body without marker and block line\n got: %q\nwant: %q", out.ReviewText, want)
	}
	// AND both fake AI providers received the same prompt
	runCalls := runProvider.GenerateCalls()
	rec.mu.Lock()
	providers := append([]*testfake.FakeProvider(nil), rec.providers...)
	rec.mu.Unlock()
	if len(providers) != 1 {
		t.Fatalf("review_mr built %d providers, want 1", len(providers))
	}
	mcpCalls := providers[0].GenerateCalls()
	if len(runCalls) != 1 || len(mcpCalls) != 1 {
		t.Fatalf("provider calls run=%d review_mr=%d, want 1 each", len(runCalls), len(mcpCalls))
	}
	if runCalls[0].Prompt != mcpCalls[0].Prompt {
		t.Errorf("prompts differ between Run and review_mr (run %d bytes, review_mr %d bytes)",
			len(runCalls[0].Prompt), len(mcpCalls[0].Prompt))
	}
	if n := mcpGL.PostNoteCallCount() + mcpGL.UpdateNoteCallCount(); n != 0 {
		t.Errorf("review_mr wrote to GitLab %d times, want 0", n)
	}
}
