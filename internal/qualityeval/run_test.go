package qualityeval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/diff"
	mrerrors "mrinspect/internal/errors"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/project"
	"mrinspect/internal/prompt"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/testfake"
	"mrinspect/internal/validator"
)

const (
	reviewTestModel = "quality-test-model"
	jsonFence       = "```"

	// smallModelLimits leaves the diff 1360 tokens (2000 * 0.8 * 0.85).
	smallModelLimits = reviewTestModel + ":2000"
)

// Words an incomplete outcome's Reason uses to name what decided it.
const (
	reasonToolError    = "tool error"
	reasonFailed       = "request failed"
	reasonCount        = "request count"
	reasonPartial      = "partial"
	reasonUnstructured = "no structured findings"
	reasonFallback     = "single review"
	reasonDropped      = "size budget"
	reasonUnavailable  = "diff unavailable"
)

// reviewEnv lists the variables that change a prompt, retrieval, embeddings,
// logs or the GitLab connection. The tests run with all of them unset.
var reviewEnv = []string{
	"MRI_SERVICE_NAME", "MRI_SERVICE_TYPE", "PROJECTS_DIR",
	"ANTHROPIC_MAX_TOKENS", "GEMINI_MAX_TOKENS", "OPENAI_MAX_TOKENS",
	"ANTHROPIC_MODEL", "GEMINI_MODEL", "OPENAI_MODEL",
	"MRI_DIFF_PROMPT_SHARE", "MRI_PROMPT_BUDGET_FACTOR", "MRI_MODEL_LIMITS",
	"MRI_LANE_CONCURRENCY", "MRI_REVIEW_MODE", "IS_SELF_REFLECTION",
	"MRI_REVIEW_ENRICHMENT", "MRI_INCREMENTAL_REVIEW", "MRI_REVIEW_DUMP_ENABLED",
	"MRI_RAG_ENABLED", "MRI_RAG_BACKEND", "MRI_RAG_SOURCE", "MRI_RAG_STORE",
	"MRI_RAG_PACKAGE_VERSION", "MRI_RAG_ON_NORMATIVE_EVICTION",
	"MRI_RAG_EMBEDDINGS", "MRI_RAG_EMBED_KEY", "MRI_EMBED_PROVIDER",
	"MRI_AI_LOG_DIR", "AI_REVIEW_METRICS_FILE", "MRI_AI_REMOTE_STATE",
	"AI_RETRY_ATTEMPTS", "API_RETRY_ATTEMPTS",
	"GITLAB_TOKEN", "GITLAB_API_BASE", "AI_PROVIDER_KEY",
	"CI_PIPELINE_SOURCE", "CI_PROJECT_ID", "CI_MERGE_REQUEST_IID",
}

// clearReviewEnv unsets reviewEnv until the test ends: some readers treat an
// empty value as configured.
func clearReviewEnv(t *testing.T) {
	t.Helper()
	for _, name := range reviewEnv {
		t.Setenv(name, "") // registers the restore
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeClock moves only when something sleeps on it.
type fakeClock struct {
	mu      sync.Mutex
	elapsed time.Duration
	onSleep func()
}

func (c *fakeClock) now() time.Time { return time.Unix(1_000_000, 0).Add(c.sinceStart()) }

func (c *fakeClock) sinceStart() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	if c.onSleep != nil {
		c.onSleep()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.elapsed += d
	return ctx.Err()
}

// fakeModel is a provider that answers through reply and records every prompt.
// reply gets the 1-based number of the request.
type fakeModel struct {
	reply func(n int, prompt string) (string, error)

	mu      sync.Mutex
	prompts []string
}

func (m *fakeModel) Name() string { return "fake" }

func (m *fakeModel) Generate(_ context.Context, prompt string, _ ai.GenerateOptions) (string, error) {
	m.mu.Lock()
	m.prompts = append(m.prompts, prompt)
	n := len(m.prompts)
	m.mu.Unlock()
	return m.reply(n, prompt)
}

func (m *fakeModel) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.prompts)
}

// always answers every request the same way.
func always(text string, err error) func(int, string) (string, error) {
	return func(int, string) (string, error) { return text, err }
}

// byLane answers a lane request with the reply of the lane its prompt names.
func byLane(replies map[string]func() (string, error)) func(int, string) (string, error) {
	return func(_ int, prompt string) (string, error) {
		for id, reply := range replies {
			if strings.Contains(prompt, "Current lane ID: "+id+"\n") {
				return reply()
			}
		}
		return "", errors.New("prompt names no known lane")
	}
}

func replies(text string, err error) func() (string, error) {
	return func() (string, error) { return text, err }
}

// reviewProse is a review text that passes the content check on its own.
func reviewProse(note string) string {
	return "## Code Review\n\n## Findings\n\n" + note + "\n\n## Verdict\n\n" +
		"Changes requested: the points above should be settled before this change is merged.\n"
}

// structuredReply is a valid reply of a single review. findings is the content
// of the JSON array.
func structuredReply(note, findings string) string {
	return reviewProse(note) + "MRINSPECT-FINDINGS-JSON\n" + jsonFence + "json\n" +
		`{"laneId":"single","findings":[` + findings + "]}\n" + jsonFence
}

// laneReply is a valid reply of one lane with one finding.
func laneReply(id string) string {
	return jsonFence + "json\n" + fmt.Sprintf(
		`{"laneId":%q,"findings":[{"title":"Finding of %s","severity":"high","rationale":"It breaks.","file":"%salpha.go","line":11}]}`,
		id, id, fixtureRoot) + "\n" + jsonFence
}

// oneFinding is one entry of a findings array.
const oneFinding = `{"title":"Unchecked value","severity":"high","rationale":"It can be nil.","file":"testdata/quality-fixture/alpha.go","line":11}`

// reviewCase is a one-file planted case that adds the line added.
func reviewCase(t *testing.T, id, title, description, added string) Case {
	t.Helper()
	path := fixtureRoot + "alpha.go"
	raw := []byte(fixtureDiff(path, added))
	files, err := ParseDiff(raw)
	if err != nil {
		t.Fatalf("parse fixture diff: %v", err)
	}
	return Case{
		ID: id, Kind: kindPlanted, Title: title, Description: description, Diff: id + ".diff",
		Regions: []Region{{File: path, StartLine: 11, EndLine: 11}},
		Files:   files, RawDiff: raw,
	}
}

func plainCase(t *testing.T) Case {
	t.Helper()
	return reviewCase(t, "case-alpha", "change alpha", "", "alpha := 1")
}

// projectsFixture is a projects directory under construction: path relative to
// the directory, to content.
type projectsFixture map[string]string

// laneYAML declares one lane. It asks for a resource set that never exists.
func laneYAML(id string, enabled bool) string {
	return fmt.Sprintf("  - id: %s\n    enabled: %t\n    template: projects/lanes/%s.md\n    intent: check %s\n"+
		"    resources:\n      sets: [house-rules]\n", id, enabled, id, id)
}

// oneLane has alpha enabled and beta disabled.
func oneLane() projectsFixture {
	return projectsFixture{
		"registry.yaml":    "defaultSystem: other\nservices:\n  quality-svc: demo\n",
		"demo/system.yaml": "name: Demo\ndescription: a demo system\n",
		"resources.yaml":   "sets: []\n",
		"lanes.yaml":       "lanes:\n" + laneYAML("alpha", true) + laneYAML("beta", false),
		"lanes/alpha.md":   "Alpha lane.\n",
		"lanes/beta.md":    "Beta lane.\n",
	}
}

// twoLanes is oneLane with beta enabled by the overlay of the service's system,
// so the lane count is right only when the overlay is read.
func twoLanes() projectsFixture {
	f := oneLane()
	f["demo/lanes.yaml"] = "lanes:\n" + laneYAML("beta", true)
	return f
}

// brokenLanes is oneLane with a lane file that is not valid YAML.
func brokenLanes() projectsFixture {
	f := oneLane()
	f["lanes.yaml"] = "lanes: [\n"
	return f
}

// write puts the fixture in a new directory. A nil fixture gives a directory
// that does not exist.
func (f projectsFixture) write(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "projects")
	for name, body := range f {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// reviewConfig is a loaded config whose review switches are all in the state
// REQ-02 does not want, so a review that keeps them behaves differently.
func reviewConfig(projectsDir, logDir string) *config.Config {
	return &config.Config{
		AIProvider: config.ProviderGemini,
		Providers: map[config.AIProvider]config.ProviderConfig{
			config.ProviderGemini: {Model: reviewTestModel, MaxTokens: 100},
		},
		ModelLimits:       reviewTestModel + ":200000",
		ReviewMode:        "multi",
		SelfReflection:    true,
		ReviewDumpEnabled: true,
		RAGEmbedding:      config.RAGEmbeddingConfig{Enabled: true, Provider: "openai", Key: "fake-embedding-key"},
		Service:           config.ServiceConfig{Name: "quality-svc", Type: "backend"},
		Projects: config.ProjectsConfig{
			Directory:    projectsDir,
			RegistryFile: filepath.Join(projectsDir, "registry.yaml"),
			SharedDir:    filepath.Join(projectsDir, "_shared"),
		},
		API:         config.APIConfig{RetryAttempts: 3, AILogDir: filepath.Join(logDir, "ai")},
		Validation:  config.DefaultValidation(), // three attempts per review
		MetricsFile: filepath.Join(logDir, "metrics.json"),
		Enrichment:  config.EnrichmentConfig{Enabled: true},
		Incremental: config.IncrementalConfig{Enabled: true},
	}
}

func discardLogger() *logger.Logger {
	return logger.NewWithWriter(slog.LevelError, "", io.Discard)
}

// checkLanes fails the test when the fixture does not load as intended, which
// would otherwise look like the behavior under test.
func checkLanes(t *testing.T, cfg *config.Config, want int) {
	t.Helper()
	loaded, err := project.NewLoader(cfg.Projects).LoadProfile(cfg.Service.Name, cfg.Service.Type)
	if err != nil {
		t.Fatalf("fixture: load profile: %v", err)
	}
	registry, err := lane.LoadWithProjectsDir(".", cfg.Projects.Directory, loaded.SystemDirectory)
	if err != nil {
		t.Fatalf("fixture: load lanes: %v", err)
	}
	enabled := 0
	for _, l := range registry.Lanes {
		if l.Enabled {
			enabled++
		}
	}
	if enabled != want {
		t.Fatalf("fixture: %d enabled lanes, want %d", enabled, want)
	}
}

// review runs one review of c without pacing and checks what holds for every
// review: no setup error, findings never nil, and the config left alone.
func review(t *testing.T, cfg *config.Config, model *fakeModel, c Case, mode string) ReviewOutcome {
	t.Helper()
	before := *cfg
	before.Providers = map[config.AIProvider]config.ProviderConfig{}
	for name, p := range cfg.Providers {
		before.Providers[name] = p
	}
	before.Validation.AllowedExtensions = slices.Clone(cfg.Validation.AllowedExtensions)

	clock := &fakeClock{}
	got, err := ReviewOnce(t.Context(), ReviewDeps{
		Cfg: cfg, Provider: model, ProjectsDir: cfg.Projects.Directory,
		Pacer: NewPacer(0, clock.now, clock.sleep), Logger: discardLogger(),
	}, c, mode)
	if err != nil {
		t.Fatalf("ReviewOnce: %v", err)
	}
	if got.Findings == nil {
		t.Error("Findings is nil, want an empty slice at least")
	}
	if !reflect.DeepEqual(*cfg, before) {
		t.Errorf("the caller's config was changed:\n got %+v\nwant %+v", *cfg, before)
	}
	return got
}

// refusingTransport records every HTTP request and refuses it.
type refusingTransport struct {
	mu   sync.Mutex
	urls []string
}

func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.urls = append(r.urls, req.URL.String())
	return nil, errors.New("no network in this test")
}

// TestRun_ReviewsThroughToolWithCaseData covers REQ-02 / S-02.
func TestRun_ReviewsThroughToolWithCaseData(t *testing.T) {
	clearReviewEnv(t)
	transport := &refusingTransport{}
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })

	logDir := t.TempDir()
	cfg := reviewConfig(oneLane().write(t), logDir)
	checkLanes(t, cfg, 1)
	reply := structuredReply("Two findings.",
		`{"title":"First","severity":"high","rationale":"It breaks.","file":"testdata/quality-fixture/alpha.go","line":11,"endLine":13},`+
			`{"title":"Second","severity":"low","rationale":"It is unclear.","file":"testdata/quality-fixture/other.go","line":4}`)

	c := reviewCase(t, "case-alpha", "title of alpha", "description of alpha", "alphaAdded := lookup(1)")
	model := &fakeModel{reply: always(reply, nil)}
	got := review(t, cfg, model, c, "single")

	if !got.Complete || got.Reason != "" || !got.Structured {
		t.Errorf("Complete = %t, Reason = %q, Structured = %t, want true, empty, true", got.Complete, got.Reason, got.Structured)
	}
	if got.Requests != 1 || got.Failed != 0 || got.Expected != 1 {
		t.Errorf("Requests, Failed, Expected = %d, %d, %d, want 1, 0, 1", got.Requests, got.Failed, got.Expected)
	}
	first, firstEnd, second := 11, 13, 4
	want := []Finding{
		{File: "testdata/quality-fixture/alpha.go", Line: &first, EndLine: &firstEnd, Severity: "high"},
		{File: "testdata/quality-fixture/other.go", Line: &second, Severity: "low"},
	}
	if !reflect.DeepEqual(got.Findings, want) {
		t.Errorf("Findings = %s, want %s", showFindings(got.Findings), showFindings(want))
	}
	if entries, err := os.ReadDir(logDir); err != nil || len(entries) != 0 {
		t.Errorf("log directory holds %v (err %v), want no transcript and no metrics", entries, err)
	}

	// A second case shows which merge request fields come from the case and
	// which are fixed.
	other := reviewCase(t, "case-bravo", "title of bravo", "description of bravo", "bravoAdded := lookup(2)")
	otherModel := &fakeModel{reply: always(reply, nil)}
	review(t, cfg, otherModel, other, "single")

	if urls := transport.urls; len(urls) != 0 {
		t.Errorf("HTTP requests were made: %v", urls)
	}
	sent, otherSent := model.sent(), otherModel.sent()
	if len(sent) != 1 || len(otherSent) != 1 {
		t.Fatalf("provider requests = %d and %d, want 1 each", len(sent), len(otherSent))
	}
	for _, text := range []string{"title of alpha", "description of alpha", "+alphaAdded := lookup(1)", "+++ b/" + fixtureRoot + "alpha.go"} {
		if !strings.Contains(sent[0], text) {
			t.Errorf("prompt does not contain %q", text)
		}
	}
	if strings.Contains(otherSent[0], "alphaAdded") || !strings.Contains(otherSent[0], "+bravoAdded := lookup(2)") {
		t.Error("the second prompt does not carry the second case's diff")
	}
	for name, rule := range map[string]*regexp.Regexp{
		"merge request number": regexp.MustCompile(`(?m)^\*\*MR\*\*: !([1-9]\d*) `),
		"author":               regexp.MustCompile(`(?m)^\*\*Author\*\*: (\S.*)$`),
		"branches":             regexp.MustCompile("(?m)^\\*\\*Branch\\*\\*: (`[^`]+` → `[^`]+`)$"),
	} {
		a, b := rule.FindStringSubmatch(sent[0]), rule.FindStringSubmatch(otherSent[0])
		if a == nil || b == nil || a[1] != b[1] {
			t.Errorf("%s = %q and %q, want the same non-empty value for both cases", name, a, b)
		}
	}
}

// showFindings prints findings with their line numbers instead of pointers.
func showFindings(findings []Finding) string {
	line := func(n *int) string {
		if n == nil {
			return "none"
		}
		return fmt.Sprint(*n)
	}
	var out []string
	for _, f := range findings {
		out = append(out, fmt.Sprintf("%s:%s-%s %s", f.File, line(f.Line), line(f.EndLine), f.Severity))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// loseProjectsAfterLaneLoad makes the project settings of dir disappear right
// after the lane file is first read: the lane file becomes a FIFO, and its
// writer removes the registry before the reader can see the end of the file.
func loseProjectsAfterLaneLoad(t *testing.T, dir string) {
	t.Helper()
	lanes, next := filepath.Join(dir, "lanes.yaml"), filepath.Join(dir, "lanes.next")
	body, err := os.ReadFile(lanes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(lanes, next); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(lanes, 0o600); err != nil {
		t.Fatalf("make FIFO: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(lanes, os.O_WRONLY, 0) // blocks until a reader opens it
		if err != nil {
			done <- err
			return
		}
		_, err = w.Write(body)
		done <- errors.Join(err, os.Remove(filepath.Join(dir, "registry.yaml")), os.Rename(next, lanes), w.Close())
	}()
	t.Cleanup(func() {
		// Opening the read end lets a writer nobody read from finish.
		r, err := os.OpenFile(lanes, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Errorf("release FIFO writer: %v", err)
			return
		}
		if err := <-done; err != nil {
			t.Errorf("FIFO writer: %v", err)
		}
		_ = r.Close()
	})
}

// completionTest is one review and the outcome the completion rules give it.
type completionTest struct {
	name     string
	mode     string
	projects projectsFixture
	lanes    int  // enabled lanes the fixture must load with; 0 = not checked
	loseLoad bool // the settings disappear after the lane count is taken
	limits   string
	files    []FileDiff // added to the case
	reply    func(n int, prompt string) (string, error)

	complete     bool
	unstructured bool // complete without structured findings
	findings     int  // checked when complete
	calls        int
	failed       int
	expected     int
	reasons      []string // Reason names one of these; several when several rules fail at once
}

func (tc completionTest) run(t *testing.T) {
	cfg := reviewConfig(tc.projects.write(t), t.TempDir())
	if tc.lanes > 0 {
		checkLanes(t, cfg, tc.lanes)
	}
	if tc.loseLoad {
		loseProjectsAfterLaneLoad(t, cfg.Projects.Directory)
	}
	if tc.limits != "" {
		cfg.ModelLimits = tc.limits
	}
	c := plainCase(t)
	c.Files = append(c.Files, tc.files...)
	model := &fakeModel{reply: tc.reply}

	got := review(t, cfg, model, c, tc.mode)

	if got.Complete != tc.complete {
		t.Errorf("Complete = %t (Reason %q), want %t", got.Complete, got.Reason, tc.complete)
	}
	if n := len(model.sent()); n != tc.calls || got.Requests != tc.calls {
		t.Errorf("provider calls = %d, Requests = %d, want %d", n, got.Requests, tc.calls)
	}
	if got.Failed != tc.failed {
		t.Errorf("Failed = %d, want %d", got.Failed, tc.failed)
	}
	if got.Expected != tc.expected {
		t.Errorf("Expected = %d, want %d", got.Expected, tc.expected)
	}
	if tc.complete {
		if got.Reason != "" {
			t.Errorf("Reason = %q, want empty", got.Reason)
		}
		if got.Structured == tc.unstructured || len(got.Findings) != tc.findings {
			t.Errorf("Structured = %t with %d findings, want %t with %d",
				got.Structured, len(got.Findings), !tc.unstructured, tc.findings)
		}
		return
	}
	named := slices.ContainsFunc(tc.reasons, func(want string) bool {
		return strings.Contains(strings.ToLower(got.Reason), want)
	})
	if !named {
		t.Errorf("Reason = %q, want it to name one of %q", got.Reason, tc.reasons)
	}
}

// checkReplies fails the test when a canned reply is not what its name says.
func checkReplies(t *testing.T) {
	t.Helper()
	check := validator.New(config.Config{})
	if err := check.ValidateReviewContent(reviewProse("Nothing to report.")); err != nil {
		t.Fatalf("fixture: review text is refused: %v", err)
	}
	if err := check.ValidateReviewContent("no review"); err == nil {
		t.Fatal("fixture: the invalid review text is accepted")
	}
	parsed, err := lane.Parse(laneReply("beta"), lane.ParseLimits{
		MaxResponseBytes: lane.DefaultMaxResponseBytes, MaxFindings: lane.DefaultMaxFindings,
		MaxJSONDepth: lane.DefaultMaxJSONDepth, MaxFieldChars: lane.DefaultMaxFieldChars,
	})
	if err != nil || parsed.LaneID != "beta" || len(parsed.Findings) != 1 {
		t.Fatalf("fixture: lane reply parses as %+v, %v", parsed, err)
	}
}

// TestRun_CompletionRules covers REQ-02 / S-03: its ten cases, in its order.
func TestRun_CompletionRules(t *testing.T) {
	clearReviewEnv(t)
	checkReplies(t)
	refused := errors.New("provider refused")
	valid := structuredReply("One finding.", oneFinding)

	for _, tc := range []completionTest{
		{name: "01 single valid", mode: "single", projects: oneLane(), lanes: 1,
			reply:    always(valid, nil),
			complete: true, findings: 1, calls: 1, expected: 1},
		{name: "02 single without findings block", mode: "single", projects: oneLane(), lanes: 1,
			reply:    always(reviewProse("Nothing to report."), nil),
			complete: true, unstructured: true, calls: 1, expected: 1},
		{name: "03 single provider error", mode: "single", projects: oneLane(), lanes: 1,
			reply: always("", refused),
			calls: 1, failed: 1, expected: 1, reasons: []string{reasonToolError, reasonFailed}},
		{name: "04 single invalid content", mode: "single", projects: oneLane(), lanes: 1,
			reply: always("no review", nil),
			calls: 1, expected: 1, reasons: []string{reasonToolError}},
		{name: "05 reflect second request fails", mode: "reflect", projects: oneLane(), lanes: 1,
			reply: func(n int, _ string) (string, error) {
				if n == 1 {
					return valid, nil
				}
				return "", refused
			},
			calls: 2, failed: 1, expected: 2, reasons: []string{reasonFailed}},
		{name: "06 multi both lanes fail", mode: "multi", projects: twoLanes(), lanes: 2,
			reply: always("", refused),
			calls: 2, failed: 2, expected: 2, reasons: []string{reasonFailed, reasonUnstructured}},
		{name: "07 multi one lane fails", mode: "multi", projects: twoLanes(), lanes: 2,
			reply: byLane(map[string]func() (string, error){
				"alpha": replies(laneReply("alpha"), nil), "beta": replies("", refused)}),
			calls: 2, failed: 1, expected: 2, reasons: []string{reasonFailed, reasonPartial}},
		{name: "08 multi malformed lane file", mode: "multi", projects: brokenLanes(),
			reply: always(valid, nil),
			calls: 1, expected: 0, reasons: []string{reasonCount, reasonFallback}},
		{name: "09 multi no lane parses", mode: "multi", projects: twoLanes(), lanes: 2,
			reply: always("not JSON", nil),
			calls: 2, expected: 2, reasons: []string{reasonUnstructured}},
		{name: "10 multi one lane falls back to single", mode: "multi", projects: oneLane(), lanes: 1, loseLoad: true,
			reply: always(valid, nil),
			calls: 1, expected: 1, reasons: []string{reasonFallback}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// TestRun_CompletionRulesAlone covers the REQ-02 conditions that S-03 leaves out
// or only meets together with another one: each decides a review by itself.
func TestRun_CompletionRulesAlone(t *testing.T) {
	clearReviewEnv(t)
	valid := structuredReply("One finding.", oneFinding)
	big := fixtureRoot + "big.go"

	for _, tc := range []completionTest{
		{name: "too few requests", mode: "reflect", projects: nil, // reflect stops after one without settings
			reply: always(valid, nil),
			calls: 1, expected: 2, reasons: []string{reasonCount}},
		{name: "partial result", mode: "multi", projects: twoLanes(), lanes: 2,
			reply: byLane(map[string]func() (string, error){
				"alpha": replies(laneReply("alpha"), nil), "beta": replies("not JSON", nil)}),
			calls: 2, expected: 2, reasons: []string{reasonPartial}},
		{name: "file dropped for size", mode: "single", projects: oneLane(), limits: smallModelLimits,
			files: []FileDiff{bigFile(big)},
			reply: always(valid, nil),
			calls: 1, expected: 1, reasons: []string{reasonDropped}},
		{name: "file without diff", mode: "single", projects: oneLane(),
			files: []FileDiff{{OldPath: big, NewPath: big}},
			reply: always(valid, nil),
			calls: 1, expected: 1, reasons: []string{reasonUnavailable}},
		{name: "model text about skipped files", mode: "single", projects: oneLane(),
			reply: always(structuredReply("Degraded entries: 3, skipped files: 2. The code prints "+
				"_Dropped for diff size budget: x.go_ and _Not reviewed (diff unavailable from GitLab): y.go_ itself.", oneFinding), nil),
			complete: true, findings: 1, calls: 1, expected: 1},
	} {
		t.Run(tc.name, tc.run)
	}
}

// bigFile is a changed file that does not fit smallModelLimits.
func bigFile(path string) FileDiff {
	return FileDiff{
		OldPath: path, NewPath: path, Changed: true,
		Hunks:  "@@ -1,0 +1,400 @@\n" + strings.Repeat("+var big = \"padding padding padding\"\n", 400),
		Ranges: []LineRange{{Start: 1, End: 400}},
	}
}

// TestRun_PacesEveryProviderRequest covers REQ-02 / S-10.
func TestRun_PacesEveryProviderRequest(t *testing.T) {
	clearReviewEnv(t)
	checkReplies(t)
	const interval = 13 * time.Second

	t.Run("reflect across two reviews", func(t *testing.T) {
		cfg := reviewConfig(oneLane().write(t), t.TempDir())
		checkLanes(t, cfg, 1)
		clock := &fakeClock{}
		var starts []time.Duration
		model := &fakeModel{reply: func(n int, _ string) (string, error) {
			starts = append(starts, clock.sinceStart())
			if n%2 == 0 {
				return "REVIEW VALIDATED", nil
			}
			return structuredReply("One finding.", oneFinding), nil
		}}
		deps := ReviewDeps{
			Cfg: cfg, Provider: model, ProjectsDir: cfg.Projects.Directory,
			Pacer: NewPacer(interval, clock.now, clock.sleep), Logger: discardLogger(),
		}

		for _, id := range []string{"case-alpha", "case-bravo"} {
			got, err := ReviewOnce(t.Context(), deps, reviewCase(t, id, "change "+id, "", "added := 1"), "reflect")
			if err != nil {
				t.Fatalf("ReviewOnce %s: %v", id, err)
			}
			if !got.Complete || got.Requests != 2 || got.Expected != 2 {
				t.Errorf("%s: Complete = %t (Reason %q), Requests = %d, Expected = %d, want true, 2, 2",
					id, got.Complete, got.Reason, got.Requests, got.Expected)
			}
		}

		if want := []time.Duration{0, interval, 2 * interval, 3 * interval}; !slices.Equal(starts, want) {
			t.Errorf("requests started at %v, want %v", starts, want)
		}
	})

	t.Run("multi one lane at a time", func(t *testing.T) {
		cfg := reviewConfig(twoLanes().write(t), t.TempDir())
		checkLanes(t, cfg, 2)

		var mu sync.Mutex
		var starts []time.Duration
		inFlight, overlapped := 0, false
		clock := &fakeClock{onSleep: func() {
			mu.Lock()
			defer mu.Unlock()
			overlapped = overlapped || inFlight > 0
		}}
		answer := byLane(map[string]func() (string, error){
			"alpha": replies(laneReply("alpha"), nil), "beta": replies(laneReply("beta"), nil)})
		model := &fakeModel{reply: func(n int, prompt string) (string, error) {
			mu.Lock()
			starts = append(starts, clock.sinceStart())
			overlapped = overlapped || inFlight > 0
			inFlight++
			mu.Unlock()
			// Give a lane running beside this one the chance to show itself.
			for range 10_000 {
				runtime.Gosched()
			}
			mu.Lock()
			inFlight--
			mu.Unlock()
			return answer(n, prompt)
		}}

		got, err := ReviewOnce(t.Context(), ReviewDeps{
			Cfg: cfg, Provider: model, ProjectsDir: cfg.Projects.Directory,
			Pacer: NewPacer(interval, clock.now, clock.sleep), Logger: discardLogger(),
		}, plainCase(t), "multi")
		if err != nil {
			t.Fatalf("ReviewOnce: %v", err)
		}

		// The lanes ask for a resource set that does not exist, so the review text
		// ends with "Degraded entries: 2; skipped files: 0". That is no skipped file.
		if !got.Complete || !got.Structured || got.Requests != 2 || got.Expected != 2 {
			t.Errorf("Complete = %t (Reason %q), Structured = %t, Requests = %d, Expected = %d, want true, true, 2, 2",
				got.Complete, got.Reason, got.Structured, got.Requests, got.Expected)
		}
		if len(got.Findings) != 2 {
			t.Errorf("Findings = %s, want one of each lane", showFindings(got.Findings))
		}
		if want := []time.Duration{0, interval}; !slices.Equal(starts, want) {
			t.Errorf("requests started at %v, want %v", starts, want)
		}
		if overlapped {
			t.Error("the second lane went ahead before the first request returned")
		}
	})
}

// TestReview_MarkerConstantsMatchProduction checks the marker constants against
// the texts the review flow writes today (design-be, one review).
func TestReview_MarkerConstantsMatchProduction(t *testing.T) {
	clearReviewEnv(t)
	small := gitlab.Change{OldPath: "small.go", NewPath: "small.go", Diff: "@@ -1,1 +1,2 @@\n package a\n+var x = 1\n"}
	withheld := gitlab.Change{OldPath: "withheld.go", NewPath: "withheld.go", TooLarge: true}

	// The reviews have no projects directory, which is what makes multi fall back.
	reviewText := func(t *testing.T, mode string, changes ...gitlab.Change) string {
		t.Helper()
		cfg := reviewConfig(projectsFixture(nil).write(t), t.TempDir())
		cfg.ModelLimits, cfg.SelfReflection, cfg.Enrichment.Enabled = smallModelLimits, false, false
		client := &testfake.FakeGitLabClient{
			DefaultMergeRequestResponse: testfake.MergeRequestResponse{MergeRequest: gitlab.MergeRequest{IID: 1, Title: "t"}},
			DefaultMRChangesResponse:    testfake.MRChangesResponse{Changes: gitlab.MRChangesResponse{Changes: changes}},
		}
		log := discardLogger()
		out, err := reviewer.New(*cfg, client,
			&fakeModel{reply: always(structuredReply("One finding.", oneFinding), nil)},
			diff.NewAPIDiffFetcher(client, "1", "1", log), project.NewLoader(cfg.Projects),
			prompt.NewComposer(), validator.New(*cfg), mrerrors.NewHandler(*cfg, log), log,
		).ReviewWithoutPosting(t.Context(), mode)
		if err != nil {
			t.Fatalf("production review: %v", err)
		}
		return out.ReviewText
	}
	texts := map[string]string{
		"nothing skipped": reviewText(t, "single", small),
		"dropped":         reviewText(t, "single", small, Changes([]FileDiff{bigFile("big.go")})[0]),
		"unavailable":     reviewText(t, "single", small, withheld),
		"fallback":        reviewText(t, "multi", small),
	}

	for _, tc := range []struct{ name, marker, in string }{
		{"markerDroppedForBudget", markerDroppedForBudget, "dropped"},
		{"markerDiffUnavailable", markerDiffUnavailable, "unavailable"},
		{"markerSingleFallback", markerSingleFallback, "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.marker == "" {
				t.Fatalf("%s is empty; the production text is %q", tc.name, texts[tc.in])
			}
			for name, text := range texts {
				if got, want := strings.Contains(text, tc.marker), name == tc.in; got != want {
					t.Errorf("review %q contains %q = %t, want %t: %q", name, tc.marker, got, want, text)
				}
			}
		})
	}
}
