package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

// Canary strings for the failure tests: each one must never reach a tool error
// text (upstream bodies, token) or the log (diff and model reply content).
const (
	upstreamCanary = "UPSTREAMBODYK7"
	tokenCanary    = "fake-TOKENCANARYZ3"
	diffCanary     = "DIFFCANARYM2"
	replyCanary    = "REPLYCANARYQ4"
)

// syncBuffer is a log sink that is safe to write from the review goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// failureEnv is one S-07 fixture: a fake GitLab, a fake provider response and
// the config, all adjustable by a row before the server is built.
type failureEnv struct {
	gl          *testfake.FakeGitLabClient
	cfg         config.Config
	response    testfake.ProviderResponse
	responses   []testfake.ProviderResponse // queued before response, when set
	providerErr error                       // when set, ProviderFor fails
	timeout     time.Duration
	log         *syncBuffer

	mu        sync.Mutex
	providers []*testfake.FakeProvider
}

// newFailureEnv returns a fixture that would review successfully, with the
// canaries planted in the diff and the model reply.
func newFailureEnv(t *testing.T) *failureEnv {
	t.Helper()
	gl := newFixtureGitLab()
	gl.DefaultMRChangesResponse = testfake.MRChangesResponse{Changes: gitlab.MRChangesResponse{
		Changes: []gitlab.Change{{
			OldPath: "small.go", NewPath: "small.go",
			Diff: "@@ -1,2 +1,3 @@\n package a\n+var x = \"" + diffCanary + "\"\n",
		}},
		SHA: fixtureHeadSHA,
	}}
	cfg := fixtureConfig(t)
	cfg.GitLabToken = tokenCanary
	cfg.ReviewDumpEnabled = true // forced off per call; the dump must not leak either
	reply := "## Code Review\n## Findings\n| Severity | File | Issue |\n|---|---|---|\n" +
		"| low | small.go | " + replyCanary + " |\n## Verdict\nLooks fine overall, nothing blocks merging this change.\n"
	return &failureEnv{
		gl: gl, cfg: cfg, response: testfake.ProviderResponse{Output: reply},
		timeout: time.Second, log: &syncBuffer{},
	}
}

func (e *failureEnv) deps() Deps {
	deps := newTestDeps()
	deps.Cfg = e.cfg
	deps.ReviewTimeout = e.timeout
	deps.LogWriter = e.log
	deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient { return e.gl }
	deps.ProviderFor = func(config.Config, *logger.Logger) (ai.Provider, error) {
		if e.providerErr != nil {
			return nil, e.providerErr
		}
		p := &testfake.FakeProvider{Responses: e.responses, DefaultResponse: e.response}
		e.mu.Lock()
		e.providers = append(e.providers, p)
		e.mu.Unlock()
		return p, nil
	}
	return deps
}

// providerCalls is the number of Generate calls made by all providers so far.
func (e *failureEnv) providerCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, p := range e.providers {
		n += p.GenerateCallCount()
	}
	return n
}

// statusCause matches an error chain that carries a GitLab status code.
func statusCause(status int) func(error) bool {
	return func(err error) bool {
		var se gitlab.StatusError
		return errors.As(err, &se) && se.Status == status
	}
}

// validationCause matches an error chain that carries a validator code.
func validationCause(code string) func(error) bool {
	return func(err error) bool {
		var ve *validator.ValidationError
		return errors.As(err, &ve) && ve.Code == code
	}
}

// textCause matches an error whose text contains want. It is used for the two
// causes that only get a sentinel in T7 GREEN (cannot fit, all attempts failed).
func textCause(want string) func(error) bool {
	return func(err error) bool { return strings.Contains(err.Error(), want) }
}

// reviewTextOfLen returns a valid review reply of exactly n bytes.
func reviewTextOfLen(n int) string {
	head := "## Code Review\n## Findings\n## Verdict\n" + replyCanary + "\n"
	return head + strings.Repeat("x", n-len(head))
}

// TestReviewMR_ReviewTextAtTheSizeLimitSucceeds is the boundary of the
// 900000-byte limit: a review of exactly that size is returned and stored.
// The over-limit side (900001 bytes) is a row of the failure table above.
func TestReviewMR_ReviewTextAtTheSizeLimitSucceeds(t *testing.T) {
	env := newFailureEnv(t)
	env.timeout = 30 * time.Second // the 900000-byte path is slow under -race
	env.response = testfake.ProviderResponse{Output: reviewTextOfLen(maxReviewTextBytes)}
	srv, err := New(env.deps())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()

	res, out, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})

	if err != nil || res != nil {
		t.Fatalf("err=%v result=%v, want a success", err, res)
	}
	if len(out.ReviewText) != maxReviewTextBytes {
		t.Errorf("review text = %d bytes, want %d", len(out.ReviewText), maxReviewTextBytes)
	}
	if n := srv.store.Len(); n != 1 {
		t.Errorf("store holds %d reviews, want 1", n)
	}
}

// TestReviewMR_FailuresReturnCodesAndNeverPost covers REQ-03 / S-07: every
// failure row of the spec's review_mr error table returns its code, writes
// nothing to GitLab, leaves the store as it was and leaks no upstream text.
func TestReviewMR_FailuresReturnCodesAndNeverPost(t *testing.T) {
	validIn := reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID}
	hugeReview := reviewTextOfLen(maxReviewTextBytes + 1)
	var badJSON struct{}
	jsonErr := json.Unmarshal([]byte("{"), &badJSON)

	type row struct {
		name  string
		code  string
		in    reviewMRInput
		setup func(*failureEnv)
		// cause, when set, is checked against what ReviewWithoutPosting returns
		// for the same fixture, so a wrong fixture fails loudly here instead of
		// hiding behind the stub's internal_error.
		cause func(error) bool
		// cancel cancels the call once the provider has been called.
		cancel bool
		// ctxWait bounds the call; a missing timeout then ends at this limit.
		ctxWait time.Duration
	}
	inWith := func(f func(*reviewMRInput)) reviewMRInput { in := validIn; f(&in); return in }
	noReduction := func(e *failureEnv) { e.cfg.ModelLimits = "" }
	rows := []row{
		{name: "invalid_argument/empty project_id", code: "invalid_argument",
			in: inWith(func(in *reviewMRInput) { in.ProjectID = "" })},
		{name: "invalid_argument/non-digit project_id", code: "invalid_argument",
			in: inWith(func(in *reviewMRInput) { in.ProjectID = "4a2" })},
		{name: "invalid_argument/mr_iid zero", code: "invalid_argument",
			in: inWith(func(in *reviewMRInput) { in.MRIID = 0 })},
		{name: "invalid_argument/mr_iid negative", code: "invalid_argument",
			in: inWith(func(in *reviewMRInput) { in.MRIID = -3 })},
		{name: "invalid_argument/unknown mode", code: "invalid_argument",
			in: inWith(func(in *reviewMRInput) { in.Mode = "deep" })},
		{name: "cancelled/client cancels during the review", code: "cancelled", in: validIn, cancel: true,
			setup: func(e *failureEnv) { e.response.Delay = time.Hour }},
		{name: "timeout/review exceeds the time limit", code: "timeout", in: validIn,
			setup: func(e *failureEnv) {
				e.timeout = 30 * time.Millisecond
				e.response.Delay = time.Hour
			}},
		{name: "not_found/GitLab 404", code: "not_found", in: validIn, cause: statusCause(404),
			setup: func(e *failureEnv) {
				e.gl.DefaultMergeRequestResponse.Err = fmt.Errorf("%s: %w", upstreamCanary, gitlab.StatusError{Status: 404})
			}},
		{name: "forbidden/GitLab 401", code: "forbidden", in: validIn, cause: statusCause(401),
			setup: func(e *failureEnv) {
				e.gl.DefaultMergeRequestResponse.Err = fmt.Errorf("%s: %w", upstreamCanary, gitlab.StatusError{Status: 401})
			}},
		{name: "forbidden/GitLab 403", code: "forbidden", in: validIn, cause: statusCause(403),
			setup: func(e *failureEnv) {
				e.gl.DefaultMergeRequestResponse.Err = fmt.Errorf("%s: %w", upstreamCanary, gitlab.StatusError{Status: 403})
			}},
		{name: "gitlab_error/other status 500", code: "gitlab_error", in: validIn, cause: statusCause(500),
			setup: func(e *failureEnv) {
				e.gl.DefaultMergeRequestResponse.Err = fmt.Errorf("%s: %w", upstreamCanary, gitlab.StatusError{Status: 500})
			}},
		{name: "gitlab_error/no HTTP response", code: "gitlab_error", in: validIn,
			cause: func(err error) bool { var re gitlab.RequestError; return errors.As(err, &re) },
			setup: func(e *failureEnv) {
				e.gl.DefaultMergeRequestResponse.Err = fmt.Errorf("GetMergeRequest: %w", gitlab.RequestError{
					Err: errors.New("Get https://gitlab.example/api?private_token=" + tokenCanary + ": " + upstreamCanary),
				})
			}},
		{name: "gitlab_error/response cannot be parsed", code: "gitlab_error", in: validIn,
			cause: func(err error) bool { var re gitlab.RequestError; return errors.As(err, &re) },
			setup: func(e *failureEnv) {
				e.gl.DefaultMRChangesResponse.Err = fmt.Errorf("GetMRChanges: %w", gitlab.RequestError{Err: jsonErr})
			}},
		{name: "invalid_mr/IID missing", code: "invalid_mr", in: validIn, cause: validationCause("INVALID_MR"),
			setup: func(e *failureEnv) { e.gl.DefaultMergeRequestResponse.MergeRequest.IID = 0 }},
		{name: "invalid_mr/title empty", code: "invalid_mr", in: validIn, cause: validationCause("INVALID_MR"),
			setup: func(e *failureEnv) { e.gl.DefaultMergeRequestResponse.MergeRequest.Title = "" }},
		{name: "diff_rejected/EMPTY_DIFF", code: "diff_rejected", in: validIn, cause: validationCause("EMPTY_DIFF"),
			setup: func(e *failureEnv) { e.gl.DefaultMRChangesResponse.Changes.Changes = nil }},
		{name: "diff_rejected/DIFF_TOO_LARGE", code: "diff_rejected", in: validIn, cause: validationCause("DIFF_TOO_LARGE"),
			setup: func(e *failureEnv) {
				noReduction(e)
				e.cfg.Validation.MaxDiffSizeKB = 0.01
			}},
		{name: "diff_rejected/TOO_MANY_FILES", code: "diff_rejected", in: validIn, cause: validationCause("TOO_MANY_FILES"),
			setup: func(e *failureEnv) {
				noReduction(e)
				e.cfg.Validation.MaxFilesChanged = 1
				e.gl.DefaultMRChangesResponse.Changes.Changes = append(e.gl.DefaultMRChangesResponse.Changes.Changes,
					gitlab.Change{OldPath: "other.go", NewPath: "other.go", Diff: "@@ -1,1 +1,2 @@\n package b\n+var y = 2\n"})
			}},
		{name: "diff_rejected/NO_SUPPORTED_FILES", code: "diff_rejected", in: validIn, cause: validationCause("NO_SUPPORTED_FILES"),
			setup: func(e *failureEnv) { e.cfg.Validation.AllowedExtensions = []string{".py"} }},
		{name: "diff_rejected/cannot fit the prompt budget", code: "diff_rejected", in: validIn, cause: textCause("cannot fit budget"),
			setup: func(e *failureEnv) { e.cfg.ModelLimits = fixtureModel + ":10" }},
		{name: "review_failed/provider fails every attempt", code: "review_failed", in: validIn, cause: textCause("all attempts failed"),
			setup: func(e *failureEnv) {
				e.response = testfake.ProviderResponse{Err: errors.New(upstreamCanary + " " + tokenCanary)}
			}},
		{name: "review_failed/review invalid after retries", code: "review_failed", in: validIn, cause: textCause("all attempts failed"),
			setup: func(e *failureEnv) { e.response = testfake.ProviderResponse{Output: replyCanary + " too short"} }},
		{name: "review_failed/review text of 900001 bytes", code: "review_failed", in: validIn,
			ctxWait: time.Minute,
			setup: func(e *failureEnv) {
				e.timeout = 30 * time.Second // the 900001-byte path is slow under -race
				e.response = testfake.ProviderResponse{Output: hugeReview}
			}},
		{name: "internal_error/review cannot be set up", code: "internal_error", in: validIn,
			cause: textCause(upstreamCanary),
			setup: func(e *failureEnv) { e.providerErr = errors.New("provider setup: " + upstreamCanary) }},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			// GIVEN a fixture for this row, and one earlier successful review in memory
			build := func() *failureEnv {
				e := newFailureEnv(t)
				if tc.setup != nil {
					tc.setup(e)
				}
				return e
			}
			if tc.cause != nil {
				// The same fixture must really produce the intended cause.
				pre := build()
				r, err := newCallReviewer(pre.deps(), tc.in.ProjectID, strconv.Itoa(tc.in.MRIID), "single")
				if err == nil {
					_, err = r.ReviewWithoutPosting(context.Background(), "single")
				}
				if err == nil || !tc.cause(err) {
					t.Fatalf("fixture does not produce the intended cause: got %v", err)
				}
			}
			env := build()
			srv, err := New(env.deps())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			srv.store.Put(storedReview{ProjectID: "1", MRIID: 1, HeadSHA: "prior", Mode: "single", ReviewText: "prior review"})

			// WHEN the tool handler is called directly
			wait := tc.ctxWait
			if wait == 0 {
				wait = 3 * time.Second
			}
			ctx, stop := context.WithTimeout(context.Background(), wait)
			defer stop()
			if tc.cancel {
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				ctx = cctx
				go func() {
					for env.providerCalls() == 0 && ctx.Err() == nil {
						time.Sleep(5 * time.Millisecond)
					}
					cancel()
				}()
			}
			res, _, err := srv.reviewMR(ctx, tc.in)

			// THEN the result is a tool error whose text starts with the row's code
			if err != nil {
				t.Fatalf("handler returned a protocol error: %v", err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("result is not a tool error: %+v", res)
			}
			text := resultText(res)
			if !strings.HasPrefix(text, tc.code+": ") {
				t.Errorf("error text = %q, want prefix %q", text, tc.code+": ")
			}
			// AND the text carries no token and no upstream or reply content
			for _, secret := range []string{tokenCanary, upstreamCanary, diffCanary, replyCanary} {
				if strings.Contains(text, secret) {
					t.Errorf("error text leaks %q: %q", secret, text)
				}
			}
			// AND GitLab saw no PostNote and no UpdateNote
			if n := env.gl.PostNoteCallCount(); n != 0 {
				t.Errorf("PostNote calls = %d, want 0", n)
			}
			if n := env.gl.UpdateNoteCallCount(); n != 0 {
				t.Errorf("UpdateNote calls = %d, want 0", n)
			}
			// AND the store still holds only the earlier review
			if n := srv.store.Len(); n != 1 {
				t.Errorf("store holds %d reviews, want 1", n)
			}
			// AND the log carries no diff, model reply, token or upstream text
			logged := env.log.String()
			for _, secret := range []string{diffCanary, replyCanary, tokenCanary, upstreamCanary} {
				if strings.Contains(logged, secret) {
					t.Errorf("log contains %q", secret)
				}
			}
		})
	}
}

// TestReviewMR_UnavailableFindingsCarryNoCount covers REQ-03 / S-08 for the
// single-mode case: a reply without the findings delimiter is a success whose
// findings are unavailable and carry no count.
func TestReviewMR_UnavailableFindingsCarryNoCount(t *testing.T) {
	// GIVEN a single-mode reply with no delimiter line
	reply, _, _ := strings.Cut(fixtureReply, "MRINSPECT-FINDINGS-JSON")
	rec := &factoryRecorder{gl: newFixtureGitLab(), reply: reply}
	deps := newTestDeps()
	deps.Cfg = fixtureConfig(t)
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)

	// WHEN review_mr is called, then list_findings with the returned review id
	res, out := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})

	// THEN review_mr is not a tool error and findings.available is false
	if res.IsError {
		t.Fatalf("review_mr is a tool error: %q", resultText(res))
	}
	if out.Findings.Available {
		t.Errorf("findings.available = true, want false")
	}
	// AND the findings JSON has no partial, count or items key
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	findings, ok := generic["findings"].(map[string]any)
	if !ok {
		t.Fatalf("findings is not an object in %s", raw)
	}
	for _, key := range []string{"partial", "count", "items"} {
		if _, present := findings[key]; present {
			t.Errorf("findings has key %q: %v", key, findings)
		}
	}
	// AND list_findings for that review id answers no_structured_data without
	// total_count and items
	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()
	lres, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_findings", Arguments: map[string]any{"review_id": out.ReviewID}})
	if err != nil {
		t.Fatalf("list_findings: protocol error %v", err)
	}
	if lres.IsError {
		t.Fatalf("list_findings is a tool error: %q", resultText(lres))
	}
	lraw, err := json.Marshal(lres.StructuredContent)
	if err != nil {
		t.Fatalf("marshal list_findings content: %v", err)
	}
	var listed map[string]any
	if err := json.Unmarshal(lraw, &listed); err != nil {
		t.Fatalf("decode %s: %v", lraw, err)
	}
	if listed["status"] != "no_structured_data" {
		t.Errorf("list_findings status = %v, want no_structured_data", listed["status"])
	}
	for _, key := range []string{"total_count", "items"} {
		if _, present := listed[key]; present {
			t.Errorf("list_findings has key %q: %s", key, lraw)
		}
	}

	// The multi-mode case (S-08, second GIVEN): the startup project, a working
	// directory with one enabled lane, a known token budget, and every lane's
	// AI call failing.
	t.Run("multi/every lane's AI call fails", func(t *testing.T) {
		root := writeMultiLaneFixture(t, "standards")
		cfg := fixtureConfig(t)
		cfg.Projects = config.ProjectsConfig{
			Directory:    filepath.Join(root, "projects"),
			RegistryFile: filepath.Join(root, "projects", "registry.yaml"),
		}
		var mu sync.Mutex
		var providers []*testfake.FakeProvider
		gl := newFixtureGitLab()
		deps := newTestDeps()
		deps.Cfg = cfg
		deps.MCP = Config{ProjectID: fixtureProjectID, BotUserIDs: []int{7}}
		deps.MultiLane = &reviewer.MultiLaneReviewPath{
			RepoRoot: root, ModelLimits: map[string]int{fixtureModel: 1_000_000},
		}
		deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient { return gl }
		deps.ProviderFor = func(config.Config, *logger.Logger) (ai.Provider, error) {
			p := &testfake.FakeProvider{DefaultResponse: testfake.ProviderResponse{Err: errors.New("lane AI call failed")}}
			mu.Lock()
			providers = append(providers, p)
			mu.Unlock()
			return p, nil
		}

		// The fixture is valid when the multi dependency is wired by hand: every
		// lane fails, yet the review itself succeeds with unavailable findings.
		r, err := newCallReviewer(deps, fixtureProjectID, strconv.Itoa(fixtureMRIID), "multi")
		if err != nil {
			t.Fatalf("newCallReviewer: %v", err)
		}
		r.SetMultiLaneReviewPath(*deps.MultiLane)
		pctx, pcancel := context.WithTimeout(context.Background(), serverWait)
		defer pcancel()
		outcome, err := r.ReviewWithoutPosting(pctx, "multi")
		if err != nil || outcome.Findings.Available {
			t.Fatalf("fixture check: err=%v available=%v, want a success with unavailable findings", err, outcome.Findings.Available)
		}
		mu.Lock()
		providers = nil
		mu.Unlock()

		srv, err := New(deps)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		cs := connectServer(t, srv)

		// WHEN review_mr runs in multi mode, then list_findings with the review id
		res, out := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID, "mode": "multi"})

		// THEN review_mr is not a tool error and findings.available is false
		if res.IsError {
			t.Fatalf("review_mr is a tool error: %q", resultText(res))
		}
		if out.Findings.Available {
			t.Errorf("findings.available = true, want false")
		}
		// AND the lane path ran: a provider call carried the lane template
		mu.Lock()
		laneCalls := 0
		for _, p := range providers {
			for _, c := range p.GenerateCalls() {
				if strings.Contains(c.Prompt, multiLaneTemplatePrefix) {
					laneCalls++
				}
			}
		}
		mu.Unlock()
		if laneCalls == 0 {
			t.Errorf("no AI call carried the lane template: the multi-lane path did not run")
		}
		// AND findings has no partial, count or items key
		findings, ok := decodeStructured(t, res)["findings"].(map[string]any)
		if !ok {
			t.Fatalf("findings is not an object in %+v", res.StructuredContent)
		}
		for _, key := range []string{"partial", "count", "items"} {
			if _, present := findings[key]; present {
				t.Errorf("findings has key %q: %v", key, findings)
			}
		}
		// AND list_findings answers no_structured_data without total_count and items
		ctx, cancel := context.WithTimeout(context.Background(), serverWait)
		defer cancel()
		lres, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_findings", Arguments: map[string]any{"review_id": out.ReviewID}})
		if err != nil {
			t.Fatalf("list_findings: protocol error %v", err)
		}
		if lres.IsError {
			t.Fatalf("list_findings is a tool error: %q", resultText(lres))
		}
		listed := decodeStructured(t, lres)
		if listed["status"] != "no_structured_data" {
			t.Errorf("list_findings status = %v, want no_structured_data", listed["status"])
		}
		for _, key := range []string{"total_count", "items"} {
			if _, present := listed[key]; present {
				t.Errorf("list_findings has key %q: %v", key, listed)
			}
		}
	})
}

// multiLaneTemplatePrefix starts every lane template written by
// writeMultiLaneFixture, so a prompt that carries it came from a lane.
const multiLaneTemplatePrefix = "MCP-LANE-TEMPLATE::"

// writeMultiLaneFixture writes a working directory with one enabled lane, the
// default system project and a service registry, and returns its root. The
// projects directory is root/projects and the registry file root/registry.yaml.
func writeMultiLaneFixture(t *testing.T, laneID string) string {
	t.Helper()
	root := t.TempDir()
	projectsDir := filepath.Join(root, "projects")
	files := map[string]string{
		filepath.Join(projectsDir, "_lanes", laneID+".tmpl.md"): multiLaneTemplatePrefix + laneID,
		filepath.Join(projectsDir, "default", "system.yaml"):    "name: default\n",
		filepath.Join(projectsDir, "registry.yaml"):             "defaultSystem: default\n",
		filepath.Join(projectsDir, "lanes.yaml"): fmt.Sprintf(
			"lanes:\n  - id: %s\n    enabled: true\n    template: %q\n    intent: review %s\n    resources:\n      sets: []\n      tags: []\n",
			laneID, filepath.Join(projectsDir, "_lanes", laneID+".tmpl.md"), laneID),
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return root
}

// decodeStructured returns a tool result's structured content as a generic map.
func decodeStructured(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return m
}

// recordingRAGPath is a fake RAG review path that counts RetrieveForReview calls.
type recordingRAGPath struct {
	mu    sync.Mutex
	calls int
}

func (p *recordingRAGPath) RetrieveForReview(context.Context, string) (reviewer.ReviewRAGState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return reviewer.ReviewRAGState{}, nil
}

func (p *recordingRAGPath) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment covers REQ-03 / S-10.
func TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment(t *testing.T) {
	const startup, other = "100", "200"
	// GIVEN the startup project 100, bot user 7, enrichment and incremental
	// review both switched on in the process config, a fake RAG review path, and
	// a fake GitLab whose MR already carries a review note with a state line
	cfg := fixtureConfig(t)
	cfg.Enrichment.Enabled = true
	cfg.Incremental.Enabled = true
	gl := newFixtureGitLab()
	gl.DefaultListNotesResponse = testfake.ListNotesResponse{Notes: []gitlab.Note{{
		ID: 1, Author: gitlab.Author{ID: 7},
		Body: reviewer.ReviewNoteMarker + "\n" +
			reviewer.FormatState(reviewer.State{SHA: "oldsha", Base: "basesha", Mode: "single", Round: 1}) + "\nold review",
	}}}
	rag := &recordingRAGPath{}
	rec := &factoryRecorder{gl: gl, reply: fixtureReply}
	deps := newTestDeps()
	deps.Cfg = cfg
	deps.MCP = Config{ProjectID: startup, BotUserIDs: []int{7}}
	deps.RAGPath = rag
	deps.GitLabFor = rec.gitLabFor
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)
	providerCalls := func() (generate, turns int) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, p := range rec.providers {
			generate += p.GenerateCallCount()
			turns += len(p.GenerateTurnCalls())
		}
		return generate, turns
	}

	// WHEN review_mr runs for project 100
	res, _ := callReviewMR(t, cs, map[string]any{"project_id": startup, "mr_iid": fixtureMRIID})
	if res.IsError {
		t.Fatalf("review of the startup project is a tool error: %q", resultText(res))
	}
	ragAfterStartup := rag.count()
	generateAfterStartup, turnsAfterStartup := providerCalls()

	// THEN the fake RAG review path was called at least once
	if ragAfterStartup < 1 {
		t.Errorf("RAG calls while reviewing the startup project = %d, want at least 1", ragAfterStartup)
	}
	// AND the fake GitLab listed no notes and looked up no token user
	if n := gl.ListNotesCallCount(); n != 0 {
		t.Errorf("ListNotes calls during the startup review = %d, want 0", n)
	}
	if n := gl.CurrentUserCallCount(); n != 0 {
		t.Errorf("CurrentUser calls during the startup review = %d, want 0", n)
	}

	// WHEN review_mr runs for project 200
	res, _ = callReviewMR(t, cs, map[string]any{"project_id": other, "mr_iid": fixtureMRIID})
	if res.IsError {
		t.Fatalf("review of the other project is a tool error: %q", resultText(res))
	}
	generateAfterOther, turnsAfterOther := providerCalls()

	// THEN the RAG call count did not grow during the review of project 200
	if n := rag.count(); n != ragAfterStartup {
		t.Errorf("RAG calls grew from %d to %d while reviewing another project", ragAfterStartup, n)
	}
	if generateAfterOther <= generateAfterStartup {
		t.Errorf("AI calls %d -> %d: the review of project 200 did not reach the provider", generateAfterStartup, generateAfterOther)
	}
	// AND no GenerateTurn call happened in either review (enrichment is off)
	if turnsAfterStartup != 0 || turnsAfterOther != 0 {
		t.Errorf("GenerateTurn calls = %d after project 100, %d after project 200, want 0 and 0", turnsAfterStartup, turnsAfterOther)
	}
	if n := gl.ListNotesCallCount(); n != 0 {
		t.Errorf("ListNotes calls after both reviews = %d, want 0", n)
	}
	if n := gl.CurrentUserCallCount(); n != 0 {
		t.Errorf("CurrentUser calls after both reviews = %d, want 0", n)
	}

	// WHEN review_mr runs for project 200 with mode=multi, while the review
	// permit is taken: a call that waited would hit the context deadline
	srv.permit <- struct{}{}
	t.Cleanup(func() { <-srv.permit })
	mrCallsBefore := gl.GetMergeRequestCallCount()
	providersBefore := len(rec.providers)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	mres, _, merr := srv.reviewMR(ctx, reviewMRInput{ProjectID: other, MRIID: fixtureMRIID, Mode: "multi"})

	// THEN the result is an invalid_argument tool error, returned without waiting
	if merr != nil {
		t.Fatalf("multi on another project: protocol error %v", merr)
	}
	if mres == nil || !mres.IsError || !strings.HasPrefix(resultText(mres), "invalid_argument: ") {
		t.Errorf("multi on another project = %+v, want an invalid_argument tool error", mres)
	}
	if ctx.Err() != nil {
		t.Errorf("multi on another project waited for the review permit")
	}
	// AND neither GitLab nor the AI provider was called for it
	if n := gl.GetMergeRequestCallCount(); n != mrCallsBefore {
		t.Errorf("GitLab GetMergeRequest calls grew from %d to %d", mrCallsBefore, n)
	}
	rec.mu.Lock()
	providersAfter := len(rec.providers)
	rec.mu.Unlock()
	if providersAfter != providersBefore {
		t.Errorf("provider built %d times for the rejected call, want 0", providersAfter-providersBefore)
	}
	if g, turns := providerCalls(); g != generateAfterOther || turns != turnsAfterOther {
		t.Errorf("AI calls grew to generate=%d turn=%d for the rejected call", g, turns)
	}
	if n := rag.count(); n != ragAfterStartup {
		t.Errorf("RAG calls = %d after the rejected call, want %d", n, ragAfterStartup)
	}
}

// completionLogs returns the Info records of the log that carry both a
// steps and an apiCalls field: the per-call completion logs.
func completionLogs(log *syncBuffer) []map[string]any {
	var recs []map[string]any
	for _, line := range strings.Split(log.String(), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil || rec["level"] != "INFO" {
			continue
		}
		_, hasSteps := rec["steps"]
		_, hasCalls := rec["apiCalls"]
		if hasSteps && hasCalls {
			recs = append(recs, rec)
		}
	}
	return recs
}

// TestServer_LogStatisticsAreScopedPerCall covers REQ-03 / S-21.
func TestServer_LogStatisticsAreScopedPerCall(t *testing.T) {
	// GIVEN a real GitLab client talking to an httptest server that answers
	// both MRs identically: the MR, its changes and an empty note list
	base := newFixtureGitLab()
	var mu sync.Mutex
	var requested []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v4/projects/"+fixtureProjectID+"/merge_requests/")
		iid, tail, _ := strings.Cut(rest, "/")
		n, convErr := strconv.Atoi(iid)
		if !ok || convErr != nil {
			http.NotFound(w, r)
			return
		}
		var body any
		switch tail {
		case "":
			mr := base.DefaultMergeRequestResponse.MergeRequest
			mr.IID = n
			body = mr
		case "changes":
			body = base.DefaultMRChangesResponse.Changes
		case "notes":
			body = []gitlab.Note{}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode fake GitLab response: %v", err)
		}
	}))
	t.Cleanup(ts.Close)

	cfg := fixtureConfig(t)
	cfg.GitLabToken = "test-token"
	cfg.GitLabAPIBase = ts.URL + "/api/v4"
	cfg.API.TimeoutMs = 5000
	rec := &factoryRecorder{reply: fixtureReply}
	logs := &syncBuffer{}
	deps := newTestDeps()
	deps.Cfg = cfg
	deps.MCP = Config{BotUserIDs: []int{7}}
	deps.LogWriter = logs
	deps.GitLabFor = func(c config.Config, l *logger.Logger) interfaces.IGitLabClient { return gitlab.NewClient(c, l) }
	deps.ProviderFor = rec.providerFor
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs := connectServer(t, srv)

	// WHEN review_mr (first MR), review_history and review_mr (second MR) run in order
	first, _ := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID})
	if first.IsError {
		t.Fatalf("first review_mr is a tool error: %q", resultText(first))
	}
	hctx, hcancel := context.WithTimeout(context.Background(), serverWait)
	defer hcancel()
	// review_history's result is not asserted, only that it ran between the two
	// reviews.
	if _, err := cs.CallTool(hctx, &mcp.CallToolParams{Name: "review_history",
		Arguments: map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID}}); err != nil {
		t.Fatalf("review_history: protocol error %v", err)
	}
	second, _ := callReviewMR(t, cs, map[string]any{"project_id": fixtureProjectID, "mr_iid": fixtureMRIID + 1})
	if second.IsError {
		t.Fatalf("second review_mr is a tool error: %q", resultText(second))
	}

	// the fake GitLab saw requests for both MRs
	mu.Lock()
	seen := strings.Join(requested, " ")
	mu.Unlock()
	for _, iid := range []int{fixtureMRIID, fixtureMRIID + 1} {
		want := fmt.Sprintf("/merge_requests/%d", iid)
		if !strings.Contains(seen, want) {
			t.Errorf("fake GitLab saw no request for %s; requests: %s", want, seen)
		}
	}

	// THEN each review_mr wrote one completion log with steps and apiCalls
	recs := completionLogs(logs)
	if len(recs) != 2 {
		t.Fatalf("completion logs with steps and apiCalls = %d, want 2 (one per review_mr); log:\n%s", len(recs), logs.String())
	}
	num := func(rec map[string]any, key string) float64 {
		v, ok := rec[key].(float64)
		if !ok {
			t.Errorf("completion log field %q = %v, want a number", key, rec[key])
		}
		return v
	}
	firstSteps, firstCalls := num(recs[0], "steps"), num(recs[0], "apiCalls")
	secondSteps, secondCalls := num(recs[1], "steps"), num(recs[1], "apiCalls")
	// AND the first call's apiCalls is above 0 (and so are its steps, so that
	// the equality below is not 0 == 0)
	if firstCalls <= 0 {
		t.Errorf("first completion log apiCalls = %v, want > 0", firstCalls)
	}
	if firstSteps <= 0 {
		t.Errorf("first completion log steps = %v, want > 0", firstSteps)
	}
	// AND the second call's steps and apiCalls equal the first's
	if secondSteps != firstSteps {
		t.Errorf("steps: first %v, second %v, want equal (statistics must not accumulate)", firstSteps, secondSteps)
	}
	if secondCalls != firstCalls {
		t.Errorf("apiCalls: first %v, second %v, want equal (statistics must not accumulate)", firstCalls, secondCalls)
	}
}

// gateProvider is an AI provider that ignores cancellation: every Generate
// call records its arrival and then blocks until the test closes release.
type gateProvider struct {
	release chan struct{}
	reply   string

	mu      sync.Mutex
	entries int
}

func (g *gateProvider) Generate(_ context.Context, _ string, _ ai.GenerateOptions) (string, error) {
	g.mu.Lock()
	g.entries++
	g.mu.Unlock()
	<-g.release
	return g.reply, nil
}

func (g *gateProvider) Name() string { return "gate" }

// entered is the number of Generate calls that have started so far.
func (g *gateProvider) entered() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.entries
}

// reviewCall is one review_mr handler call running in its own goroutine.
type reviewCall struct {
	cancel context.CancelFunc
	done   chan reviewCallResult
	got    bool
	res    reviewCallResult
}

type reviewCallResult struct {
	res *mcp.CallToolResult
	out reviewMROutput
	err error
}

// startReviewCall runs srv.reviewMR directly, as S-09 does; the call's
// context is cancelled by call.cancel or, at the latest, by t.Cleanup.
func startReviewCall(t *testing.T, srv *Server, wg *sync.WaitGroup) *reviewCall {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	c := &reviewCall{cancel: cancel, done: make(chan reviewCallResult, 1)}
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, out, err := srv.reviewMR(ctx, reviewMRInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})
		c.done <- reviewCallResult{res: res, out: out, err: err}
	}()
	return c
}

// await waits up to d for the call's handler to return.
func (c *reviewCall) await(d time.Duration) bool {
	if c.got {
		return true
	}
	select {
	case c.res = <-c.done:
		c.got = true
	case <-time.After(d):
	}
	return c.got
}

// pollUntil reports whether cond became true before the deadline.
func pollUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// holds reports whether cond stays true for the whole window d.
func holds(d time.Duration, cond func() bool) bool {
	return !pollUntil(d, func() bool { return !cond() })
}

// infoLogsWith counts the Info records in the JSON log whose message
// contains word (case-insensitive).
func infoLogsWith(log *syncBuffer, word string) int {
	n := 0
	for _, line := range strings.Split(log.String(), "\n") {
		var rec struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Level == "INFO" &&
			strings.Contains(strings.ToLower(rec.Msg), word) {
			n++
		}
	}
	return n
}

// TestReviewMR_RunsOneAtATimeAndHonoursCancel covers REQ-03 / S-09.
func TestReviewMR_RunsOneAtATimeAndHonoursCancel(t *testing.T) {
	const (
		settle = 150 * time.Millisecond // window for "nothing happens" checks
		wait   = 2 * time.Second        // bound for every "something happens" check
	)
	// GIVEN a provider that holds every call until released and ignores cancellation
	gate := &gateProvider{release: make(chan struct{}), reply: fixtureReply}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate.release) }) }
	var wg sync.WaitGroup
	// Cleanup order: calls are cancelled first (registered later, runs first),
	// then the gate opens so no provider stays blocked, then the goroutines are joined.
	t.Cleanup(func() {
		release()
		joined := make(chan struct{})
		go func() { wg.Wait(); close(joined) }()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Errorf("review goroutines still blocked after release")
		}
	})

	logs := &syncBuffer{}
	deps := newTestDeps()
	deps.Cfg = fixtureConfig(t)
	deps.ReviewTimeout = 30 * time.Second
	deps.LogWriter = logs
	gl := newFixtureGitLab()
	deps.GitLabFor = func(config.Config, *logger.Logger) interfaces.IGitLabClient { return gl }
	deps.ProviderFor = func(config.Config, *logger.Logger) (ai.Provider, error) { return gate, nil }
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// WHEN the first call is in progress
	first := startReviewCall(t, srv, &wg)
	if !pollUntil(5*time.Second, func() bool { return gate.entered() == 1 }) {
		t.Fatalf("first review never reached the provider (entered=%d)", gate.entered())
	}

	// AND review_history is called: it does not wait for the running review
	histDone := make(chan error, 1)
	go func() {
		hctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _, herr := srv.reviewHistory(hctx, reviewHistoryInput{ProjectID: fixtureProjectID, MRIID: fixtureMRIID})
		histDone <- herr
	}()
	select {
	case herr := <-histDone:
		if herr != nil {
			t.Errorf("review_history returned a protocol error: %v", herr)
		}
	case <-time.After(wait):
		t.Errorf("review_history did not return while a review was running")
	}

	// AND a second and a third call are sent, each confirmed to be waiting
	second := startReviewCall(t, srv, &wg)
	if !pollUntil(wait, func() bool { return srv.waiting() == 1 }) {
		t.Errorf("after the second call: waiting() = %d, want 1", srv.waiting())
	}
	third := startReviewCall(t, srv, &wg)
	if !pollUntil(wait, func() bool { return srv.waiting() == 2 }) {
		t.Errorf("after the third call: waiting() = %d, want 2", srv.waiting())
	}
	// THEN neither waiting call has started its review
	if !holds(settle, func() bool { return gate.entered() == 1 }) {
		t.Errorf("provider calls while the first review runs = %d, want 1", gate.entered())
	}

	// WHEN the second call is cancelled while it waits
	second.cancel()
	if !second.await(wait) {
		t.Errorf("the cancelled waiting call did not return promptly")
	} else {
		// THEN it returns cancelled, without the provider ever being called for it
		if second.res.err != nil {
			t.Errorf("second call: protocol error %v", second.res.err)
		} else if r := second.res.res; r == nil || !r.IsError || !strings.HasPrefix(resultText(r), "cancelled: ") {
			t.Errorf("second call result = %+v, want a cancelled tool error", r)
		}
		// AND an Info log records that it was cancelled while waiting
		if n := infoLogsWith(logs, "cancel"); n != 1 {
			t.Errorf("Info logs about a cancelled wait = %d, want 1; log:\n%s", n, logs.String())
		}
	}
	if !pollUntil(wait, func() bool { return srv.waiting() == 1 }) {
		t.Errorf("after the second call was cancelled: waiting() = %d, want 1 (the third)", srv.waiting())
	}
	// AND before release the third review has made no AI call
	if !holds(settle, func() bool { return gate.entered() == 1 }) {
		t.Errorf("provider calls before release = %d, want 1 (the first only)", gate.entered())
	}

	// WHEN the first call is cancelled while its review is still running
	first.cancel()
	// THEN it still holds the permit: its handler has not returned and the third has not started
	if first.await(settle) {
		t.Errorf("first handler returned before its review function did")
	}
	if !holds(settle, func() bool { return gate.entered() == 1 && srv.waiting() == 1 }) {
		t.Errorf("after cancelling the running review: provider calls = %d, waiting() = %d, want 1 and 1",
			gate.entered(), srv.waiting())
	}

	// WHEN the provider is released
	release()
	for name, c := range map[string]*reviewCall{"first": first, "second": second, "third": third} {
		if !c.await(5 * time.Second) {
			t.Errorf("%s call did not return after release", name)
		}
	}
	// THEN the first returns cancelled
	if first.got {
		if first.res.err != nil {
			t.Errorf("first call: protocol error %v", first.res.err)
		} else if r := first.res.res; r == nil || !r.IsError || !strings.HasPrefix(resultText(r), "cancelled: ") {
			t.Errorf("first call result = %+v, want a cancelled tool error", r)
		}
	}
	// AND the third succeeds
	if third.got {
		if third.res.err != nil || third.res.res != nil && third.res.res.IsError || third.res.out.ReviewID == "" {
			t.Errorf("third call = %+v, want a successful review", third.res)
		}
	}
	// AND the provider was called for the first and the third review only
	if n := gate.entered(); n != 2 {
		t.Errorf("provider calls in total = %d, want 2 (first and third)", n)
	}
	// AND the store holds only the third's result
	if n := srv.store.Len(); n != 1 {
		t.Errorf("store holds %d reviews, want 1", n)
	} else if third.got {
		if _, ok := srv.store.Get(third.res.out.ReviewID); !ok {
			t.Errorf("the stored review is not the third call's (%q)", third.res.out.ReviewID)
		}
	}
	if n := srv.waiting(); n != 0 {
		t.Errorf("waiting() after everything returned = %d, want 0", n)
	}
}
