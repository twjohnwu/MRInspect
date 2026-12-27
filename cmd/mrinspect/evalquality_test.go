package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/qualityeval"
)

const (
	qualityFakeAIKey = "test-ai-key-quality-provider"
	qualityModel     = "quality-test-model"
	qualityFence     = "```"
)

// qualityReply is a valid reply of a single review with one finding.
const qualityReply = "## Code Review\n\n## Findings\n\nOne finding.\n\n## Verdict\n\n" +
	"Changes requested: the point above should be settled before this change is merged.\n" +
	"MRINSPECT-FINDINGS-JSON\n" + qualityFence + "json\n" +
	`{"laneId":"single","findings":[{"title":"Unchecked value","severity":"high","rationale":"It can be nil.","file":"testdata/quality-fixture/alpha.go","line":11}]}` +
	"\n" + qualityFence

// qualityEnv lists the variables the command or a review reads. The tests run
// with all of them unset except those the fixture sets.
var qualityEnv = []string{
	"MRI_SERVICE_NAME", "MRI_SERVICE_TYPE", "PROJECTS_DIR", "AI_PROVIDER", "AI_PROVIDER_KEY",
	"ANTHROPIC_MAX_TOKENS", "GEMINI_MAX_TOKENS", "OPENAI_MAX_TOKENS",
	"ANTHROPIC_MODEL", "GEMINI_MODEL", "OPENAI_MODEL",
	"MRI_DIFF_PROMPT_SHARE", qualityeval.PromptBudgetFactorEnv, "MRI_MODEL_LIMITS", "MAX_FILES_CHANGED",
	"MRI_LANE_CONCURRENCY", "MRI_REVIEW_MODE", "IS_SELF_REFLECTION",
	"MRI_REVIEW_ENRICHMENT", "MRI_INCREMENTAL_REVIEW", "MRI_REVIEW_DUMP_ENABLED",
	"MRI_ENRICHMENT_MAX_CALLS", "MRI_ENRICHMENT_RESULT_BYTES", "MRI_ENRICHMENT_TOOL_TIMEOUT_MS",
	"MRI_INCREMENTAL_FULL_EVERY",
	"MRI_RAG_ENABLED", "MRI_RAG_BACKEND", "MRI_RAG_SOURCE", "MRI_RAG_STORE",
	"MRI_RAG_ON_NORMATIVE_EVICTION", "MRI_RAG_EMBEDDINGS", "MRI_RAG_EMBED_KEY", "MRI_EMBED_PROVIDER",
	"MRI_AI_LOG_DIR", "AI_REVIEW_METRICS_FILE", "MRI_AI_REMOTE_STATE", "LOG_LEVEL",
	"AI_RETRY_ATTEMPTS", "API_RETRY_ATTEMPTS", "GITLAB_TOKEN", "GITLAB_API_BASE",
	"CI_PIPELINE_SOURCE", "CI_PROJECT_ID", "CI_MERGE_REQUEST_IID",
}

// qualityFixture is one command set-up in a temp dir. It stands in for the
// clock and the provider, and records what the command does with them.
type qualityFixture struct {
	t      *testing.T
	deps   qualityEvalDeps
	report string // the -report path
	stderr bytes.Buffer

	reply   func(n int) (string, error) // n is the 1-based number of the request
	elapsed time.Duration               // moves only when the command sleeps
	sentAt  []time.Duration             // one entry per provider request
	configs []config.Config             // one entry per provider built
}

func (f *qualityFixture) Name() string { return "fake" }

func (f *qualityFixture) Generate(context.Context, string, ai.GenerateOptions) (string, error) {
	f.sentAt = append(f.sentAt, f.elapsed)
	return f.reply(len(f.sentAt))
}

// newQualityFixture works in an empty directory, with a case set of two
// planted cases and a projects directory the review can load. Every request
// gets a valid reply.
func newQualityFixture(t *testing.T) *qualityFixture {
	t.Helper()
	restoreDefaultSlog(t)
	for _, name := range qualityEnv {
		t.Setenv(name, "") // registers the restore
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("AI_PROVIDER", "gemini")
	t.Setenv("AI_PROVIDER_KEY", qualityFakeAIKey)
	t.Setenv("GEMINI_MODEL", qualityModel)
	t.Setenv("MRI_MODEL_LIMITS", qualityModel+":200000")

	writeQualityFile(t, "projects/registry.yaml", "defaultSystem: demo\nservices: {}\n")
	writeQualityFile(t, "projects/demo/system.yaml", "name: Demo\ndescription: a demo system\n")
	cases := ""
	for _, name := range []string{"alpha", "bravo"} {
		file := "testdata/quality-fixture/" + name + ".go"
		cases += fmt.Sprintf("- id: case-%[1]s\n  kind: planted\n  diff: %[1]s.diff\n  title: change %[1]s\n"+
			"  regions:\n    - {file: %[2]s, start_line: 11, end_line: 11, note: the added line}\n", name, file)
		writeQualityFile(t, "cases/"+name+".diff", fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n"+
			"@@ -10,3 +10,4 @@\n first := 1\n+%[2]s := 1\n second := 2\n third := 3\n", file, name))
	}
	writeQualityFile(t, "cases.yaml", cases)

	f := &qualityFixture{
		t:      t,
		report: filepath.Join(dir, "out", "QUALITY.md"),
		reply:  func(int) (string, error) { return qualityReply, nil },
	}
	f.deps = qualityEvalDeps{
		casesPath: filepath.Join(dir, "cases.yaml"),
		diffDir:   filepath.Join(dir, "cases"),
		statePath: filepath.Join(dir, "state", "quality.jsonl"),
		newProvider: func(cfg config.Config, _ *logger.Logger) (ai.Provider, error) {
			f.configs = append(f.configs, cfg)
			return f, nil
		},
		now: func() time.Time { return time.Unix(1_000_000, 0).Add(f.elapsed) },
		sleep: func(ctx context.Context, d time.Duration) error {
			f.elapsed += d
			return ctx.Err()
		},
		stdout: &bytes.Buffer{},
		stderr: &f.stderr,
	}
	return f
}

func writeQualityFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// run runs the command with -quality, -report and args, and returns the exit code.
func (f *qualityFixture) run(ctx context.Context, args ...string) int {
	f.t.Helper()
	f.stderr.Reset()
	return qualityEval(ctx, append([]string{"-quality", "-report", f.report}, args...), nil, f.deps)
}

func (f *qualityFixture) incompleteReport() string {
	return strings.TrimSuffix(f.report, ".md") + ".incomplete.md"
}

// checkFiles checks which of the two report files exist.
func (f *qualityFixture) checkFiles(complete, incomplete bool) {
	f.t.Helper()
	for path, want := range map[string]bool{f.report: complete, f.incompleteReport(): incomplete} {
		_, err := os.Stat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.t.Fatal(err)
		}
		if got := err == nil; got != want {
			f.t.Errorf("%s exists = %t, want %t", filepath.Base(path), got, want)
		}
	}
}

// checkRefused checks that nothing was built, sent or reported.
func (f *qualityFixture) checkRefused(code int) {
	f.t.Helper()
	if code == 0 {
		f.t.Error("exit code = 0, want non-zero")
	}
	if len(f.configs) != 0 || len(f.sentAt) != 0 {
		f.t.Errorf("%d providers built and %d requests sent, want none", len(f.configs), len(f.sentAt))
	}
	f.checkFiles(false, false)
}

func (f *qualityFixture) stateLines() int {
	f.t.Helper()
	data, err := os.ReadFile(f.deps.statePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.t.Fatal(err)
	}
	return bytes.Count(data, []byte("\n"))
}

func TestQualityEval_CompleteRunThenResume(t *testing.T) {
	f := newQualityFixture(t)
	logDir := filepath.Join(t.TempDir(), "ai-log")
	t.Setenv("MRI_AI_LOG_DIR", logDir)
	t.Setenv("API_RETRY_ATTEMPTS", "4")

	const want = 2 * 2 * qualityeval.RunsPerCase // cases, modes, runs
	const requests = 2 * (1 + 2) * qualityeval.RunsPerCase
	if code := f.run(t.Context(), "-modes", "single,reflect"); code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout: %s", code, f.deps.stdout)
	}
	if len(f.sentAt) != requests || f.stateLines() != want {
		t.Errorf("%d requests and %d state lines, want %d and %d", len(f.sentAt), f.stateLines(), requests, want)
	}
	f.checkFiles(true, false)
	if out := f.stderr.String(); !strings.Contains(out, f.report) || strings.Contains(out, "stopped") {
		t.Errorf("stderr = %q, want the report path and no stop", out)
	}
	if len(f.configs) != 1 {
		t.Fatalf("%d providers built, want 1", len(f.configs))
	}
	if api := f.configs[0].API; api.RetryAttempts != 1 || !api.DisableSDKRetry || api.AILogDir != "" {
		t.Errorf("provider built with attempts %d, SDK retry disabled %t, log dir %q, want 1, true, empty",
			api.RetryAttempts, api.DisableSDKRetry, api.AILogDir)
	}

	if code := f.run(t.Context(), "-modes", "single,reflect"); code != 0 {
		t.Errorf("second exit code = %d, want 0", code)
	}
	if len(f.sentAt) != requests || len(f.configs) != 1 || f.stateLines() != want {
		t.Errorf("after the second run: %d requests, %d providers, %d state lines, want %d, 1, %d",
			len(f.sentAt), len(f.configs), f.stateLines(), requests, want)
	}
	f.checkFiles(true, false)
}

func TestQualityEval_ModesShareOnePacer(t *testing.T) {
	f := newQualityFixture(t)
	if code := f.run(t.Context(), "-modes", "single,reflect", "-interval", "13s"); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var want []time.Duration
	for i := range 2 * (1 + 2) * qualityeval.RunsPerCase {
		want = append(want, time.Duration(i)*13*time.Second)
	}
	if !slices.Equal(f.sentAt, want) {
		t.Errorf("requests sent at %v, want %v", f.sentAt, want)
	}
}

func TestQualityEval_RefusedBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, f *qualityFixture)
	}{
		{"invalid case set", func(t *testing.T, f *qualityFixture) {
			writeQualityFile(t, f.deps.casesPath, "- id: case-alpha\n  kind: other\n")
		}},
		{"state file is a directory", func(t *testing.T, f *qualityFixture) {
			if err := os.MkdirAll(f.deps.statePath, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"no provider key", func(t *testing.T, _ *qualityFixture) {
			t.Setenv("AI_PROVIDER_KEY", "")
		}},
		{"state file in the projects directory", func(_ *testing.T, f *qualityFixture) {
			f.deps.statePath = "projects/state/quality.jsonl"
		}},
		{"state file in a projects directory that is a symlink", func(t *testing.T, f *qualityFixture) {
			if err := os.Symlink("projects", "linked"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PROJECTS_DIR", "linked")
			f.deps.statePath = filepath.Join("projects", "quality.jsonl")
		}},
		{"state directory is the missing projects directory", func(t *testing.T, f *qualityFixture) {
			t.Setenv("PROJECTS_DIR", filepath.Dir(f.deps.statePath))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualityFixture(t)
			tc.setup(t, f)
			f.checkRefused(f.run(t.Context()))
		})
	}
}

func TestCheckStateOutsideProjects_AcceptsSiblings(t *testing.T) {
	t.Chdir(t.TempDir())
	writeQualityFile(t, "projects/registry.yaml", "")
	for _, state := range []string{qualityStatePath, "projects-state/quality.jsonl"} {
		if err := checkStateOutsideProjects(state, "./projects"); err != nil {
			t.Errorf("state file %s: %v", state, err)
		}
	}
}

func TestQualityEval_StopsAfterThreeFailures(t *testing.T) {
	f := newQualityFixture(t)
	const earlier = "earlier report\n"
	writeQualityFile(t, f.report, earlier)
	f.reply = func(int) (string, error) { return "", errors.New("quota used up") }

	if code := f.run(t.Context()); code == 0 {
		t.Error("exit code = 0, want non-zero")
	}
	if len(f.sentAt) != 3 {
		t.Errorf("%d requests, want 3", len(f.sentAt))
	}
	f.checkFiles(true, true)
	if got, err := os.ReadFile(f.report); err != nil || string(got) != earlier {
		t.Errorf("report path holds %q (err %v), want it untouched", got, err)
	}
	if out := f.stderr.String(); !strings.Contains(out, f.incompleteReport()) || !strings.Contains(out, "stopped early: 3 reviews in a row") {
		t.Errorf("stderr = %q, want the report path and the reason", out)
	}
}

// TestQualityEval_OneFailureWithoutStop has the last review fail, so the loop
// ends by itself and only the slots say that the run is not complete.
func TestQualityEval_OneFailureWithoutStop(t *testing.T) {
	f := newQualityFixture(t)
	const requests = 2 * qualityeval.RunsPerCase
	f.reply = func(n int) (string, error) {
		if n == requests {
			return "", errors.New("one request failed")
		}
		return qualityReply, nil
	}
	if code := f.run(t.Context()); code == 0 {
		t.Error("exit code = 0, want non-zero")
	}
	if len(f.sentAt) != requests || f.stateLines() != requests-1 {
		t.Errorf("%d requests and %d state lines, want %d and %d", len(f.sentAt), f.stateLines(), requests, requests-1)
	}
	f.checkFiles(false, true)
	if out := f.stderr.String(); strings.Contains(out, "stopped") {
		t.Errorf("stderr = %q, want no stop", out)
	}
}

// TestQualityEval_IncompleteReportAfterStop covers the stops that come with
// slots but leave nothing, or not enough, in the state file.
func TestQualityEval_IncompleteReportAfterStop(t *testing.T) {
	t.Run("interrupted", func(t *testing.T) {
		f := newQualityFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.reply = func(n int) (string, error) {
			if n == 2 {
				cancel()
			}
			return qualityReply, nil
		}
		if code := f.run(ctx); code == 0 {
			t.Error("exit code = 0, want non-zero")
		}
		if len(f.sentAt) != 2 {
			t.Errorf("%d requests, want 2", len(f.sentAt))
		}
		f.checkFiles(false, true)
	})

	t.Run("state file cannot be written", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write a read-only file")
		}
		f := newQualityFixture(t)
		writeQualityFile(t, f.deps.statePath, "")
		if err := os.Chmod(f.deps.statePath, 0o400); err != nil {
			t.Fatal(err)
		}
		if code := f.run(t.Context()); code == 0 {
			t.Error("exit code = 0, want non-zero")
		}
		if len(f.sentAt) != 1 {
			t.Errorf("%d requests, want 1", len(f.sentAt))
		}
		f.checkFiles(false, true)
	})

	t.Run("provider cannot be built", func(t *testing.T) {
		f := newQualityFixture(t)
		built := 0
		f.deps.newProvider = func(config.Config, *logger.Logger) (ai.Provider, error) {
			built++
			return nil, errors.New("no client for key " + qualityFakeAIKey)
		}
		if code := f.run(t.Context()); code == 0 {
			t.Error("exit code = 0, want non-zero")
		}
		if built != 1 || len(f.sentAt) != 0 {
			t.Errorf("%d builds and %d requests, want 1 and 0", built, len(f.sentAt))
		}
		f.checkFiles(false, true)
		if out := fmt.Sprint(f.deps.stdout) + f.stderr.String(); strings.Contains(out, qualityFakeAIKey) || !strings.Contains(out, "no client for key") {
			t.Errorf("output = %q, want the error with the key redacted", out)
		}
	})
}

// TestQualityEval_SettingsDecideReuse changes each review setting in turn: the
// report shows the new value and every stored result counts as missing.
func TestQualityEval_SettingsDecideReuse(t *testing.T) {
	f := newQualityFixture(t)
	const perRun = 2 * qualityeval.RunsPerCase
	const otherModel = "quality-other-model"
	const limits = qualityModel + ":190000," + otherModel + ":190000"
	if code := f.run(t.Context()); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	for i, tc := range []struct{ env, value, header string }{
		{"MRI_SERVICE_NAME", "other-service", "服務名稱：other-service"},
		{"MRI_SERVICE_TYPE", "frontend", "服務類型：frontend"},
		{"GEMINI_MAX_TOKENS", "1234", "輸出 token 上限：1234"},
		{"MRI_DIFF_PROMPT_SHARE", "0.7", "diff 佔 prompt 的比例：0.7"},
		{qualityeval.PromptBudgetFactorEnv, "0.6", "prompt 預算係數：0.6"},
		{"MRI_MODEL_LIMITS", limits, "模型上限表：" + limits},
		{"GEMINI_MODEL", otherModel, "模型：" + otherModel},
	} {
		t.Setenv(tc.env, tc.value)
		if code := f.run(t.Context()); code != 0 {
			t.Fatalf("%s: exit code = %d, want 0", tc.env, code)
		}
		if want := perRun * (i + 2); len(f.sentAt) != want {
			t.Fatalf("%s: %d requests in total, want %d", tc.env, len(f.sentAt), want)
		}
		report, err := os.ReadFile(f.report)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(report), "- "+tc.header+"\n") {
			t.Errorf("%s: the report header lacks %q", tc.env, tc.header)
		}
	}
}

func TestQualityEval_RefusesOtherEvals(t *testing.T) {
	defs, err := mcpserver.ToolDefinitions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var toolNames []string
	for _, d := range defs {
		toolNames = append(toolNames, d.Name)
	}
	for _, other := range []string{"-tools", "-retrieval"} {
		t.Run(other, func(t *testing.T) {
			f := newQualityFixture(t)
			code := qualityEval(t.Context(), []string{"-quality", other, "-report", f.report}, toolNames, f.deps)
			f.checkRefused(code)
			if want := "-quality and " + other + " cannot be combined"; !strings.Contains(f.stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", f.stderr.String(), want)
			}
		})
	}
}

// TestQualityEval_FailedRequestCauseIsLogged has one request fail with an error
// that holds the provider key: the cause reaches the log, redacted, and neither
// the state file nor the report.
func TestQualityEval_FailedRequestCauseIsLogged(t *testing.T) {
	f := newQualityFixture(t)
	f.reply = func(n int) (string, error) {
		if n == 2 {
			return "", errors.New("daily quota used up for key " + qualityFakeAIKey)
		}
		return qualityReply, nil
	}
	if code := f.run(t.Context()); code == 0 {
		t.Error("exit code = 0, want non-zero")
	}

	out := fmt.Sprint(f.deps.stdout)
	const warn = `"level":"WARN","msg":"quality provider request failed","request":2,"error":"daily quota used up for key [redacted]"`
	if n := strings.Count(out, "quality provider request failed"); n != 1 || !strings.Contains(out, warn) {
		t.Errorf("%d failure lines, want 1 holding %s; output:\n%s", n, warn, out)
	}
	if strings.Contains(out, qualityFakeAIKey) {
		t.Errorf("the output holds the provider key:\n%s", out)
	}
	// The failure line is the only one: the reason of the review stays fixed words.
	if n := strings.Count(out, "quota used up"); n != 1 {
		t.Errorf("the error text is in the output %d times, want 1:\n%s", n, out)
	}
	for _, path := range []string{f.deps.statePath, f.incompleteReport()} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "quota used up") || strings.Contains(string(data), qualityFakeAIKey) {
			t.Errorf("%s holds the provider error:\n%s", filepath.Base(path), data)
		}
	}
}

func TestQualityEval_ThreeFailuresShowTheirCause(t *testing.T) {
	f := newQualityFixture(t)
	f.reply = func(int) (string, error) { return "", errors.New("quota used up") }

	if code := f.run(t.Context()); code == 0 {
		t.Error("exit code = 0, want non-zero")
	}
	out := fmt.Sprint(f.deps.stdout)
	for n := 1; n <= 3; n++ {
		want := fmt.Sprintf(`"msg":"quality provider request failed","request":%d,"error":"quota used up"`, n)
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}

// TestQualityEval_IntervalFlagSpacesRequests uses an interval other than the
// default, so that only the flag can give it.
func TestQualityEval_IntervalFlagSpacesRequests(t *testing.T) {
	f := newQualityFixture(t)
	if code := f.run(t.Context(), "-interval", "20s"); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var want []time.Duration
	for i := range 2 * qualityeval.RunsPerCase {
		want = append(want, time.Duration(i)*20*time.Second)
	}
	if !slices.Equal(f.sentAt, want) {
		t.Errorf("requests sent at %v, want %v", f.sentAt, want)
	}
}

// TestQualityEval_ConfiguredProjectsDirDecidesReuse moves the projects
// directory away from its default and changes a file there.
func TestQualityEval_ConfiguredProjectsDirDecidesReuse(t *testing.T) {
	f := newQualityFixture(t)
	dir := t.TempDir()
	t.Setenv("PROJECTS_DIR", dir)
	system := filepath.Join(dir, "demo", "system.yaml")
	writeQualityFile(t, filepath.Join(dir, "registry.yaml"), "defaultSystem: demo\nservices: {}\n")
	writeQualityFile(t, system, "name: Demo\ndescription: a demo system\n")

	const requests = 2 * qualityeval.RunsPerCase
	if code := f.run(t.Context()); code != 0 || len(f.sentAt) != requests {
		t.Fatalf("exit code = %d after %d requests, want 0 after %d", code, len(f.sentAt), requests)
	}
	writeQualityFile(t, system, "name: Demo\ndescription: a changed system\n")
	if code := f.run(t.Context()); code != 0 {
		t.Errorf("second exit code = %d, want 0", code)
	}
	if len(f.sentAt) != 2*requests {
		t.Errorf("%d requests in total, want %d: every review sent again", len(f.sentAt), 2*requests)
	}
}

// failedRequestLog runs the command with a provider whose every request fails
// with cause, and returns the log.
func failedRequestLog(t *testing.T, cause string) string {
	t.Helper()
	f := newQualityFixture(t)
	f.reply = func(int) (string, error) { return "", errors.New(cause) }
	if code := f.run(t.Context()); code == 0 {
		t.Error("exit code = 0, want non-zero")
	}
	return fmt.Sprint(f.deps.stdout)
}

// loggedCause is the end of the line of the first failed request.
func loggedCause(cause string) string {
	return `"msg":"quality provider request failed","request":1,"error":"` + cause + `"}`
}

// TestQualityEval_FailedRequestLogStopsAtLineBreak uses the shape of an SDK
// error that carries the response body, which holds model text.
func TestQualityEval_FailedRequestLogStopsAtLineBreak(t *testing.T) {
	const first = "gemini Generate: deserializeUnaryResponse: error unmarshalling response: unexpected end of JSON input"
	for name, lineBreak := range map[string]string{"line feed": "\n", "carriage return": "\r"} {
		t.Run(name, func(t *testing.T) {
			out := failedRequestLog(t, first+lineBreak+`{"candidates":[{"text":"MODEL_SENTINEL"}]}`)
			if want := loggedCause(first + " …(truncated)"); !strings.Contains(out, want) {
				t.Errorf("output lacks %s:\n%s", want, out)
			}
			for _, body := range []string{"MODEL_SENTINEL", "candidates"} {
				if strings.Contains(out, body) {
					t.Errorf("output holds %q from after the line break:\n%s", body, out)
				}
			}
		})
	}
}

// TestQualityEval_FailedRequestLogIsBounded has a long error in which byte 200
// falls inside a three-byte character.
func TestQualityEval_FailedRequestLogIsBounded(t *testing.T) {
	out := failedRequestLog(t, "x"+strings.Repeat("€", 333))
	if want := loggedCause("x" + strings.Repeat("€", 66) + " …(truncated)"); !strings.Contains(out, want) {
		t.Errorf("output lacks %s:\n%s", want, out)
	}
}

// TestQualityEval_FailedRequestLogKeepsNoPartOfAKey has the provider key lie
// across byte 200: a part of it would not be redacted.
func TestQualityEval_FailedRequestLogKeepsNoPartOfAKey(t *testing.T) {
	filler := strings.Repeat("a", 190)
	out := failedRequestLog(t, filler+qualityFakeAIKey+" rejected")
	if want := loggedCause(filler + " …(truncated)"); !strings.Contains(out, want) {
		t.Errorf("output lacks %s:\n%s", want, out)
	}
	if strings.Contains(out, qualityFakeAIKey[:8]) {
		t.Errorf("the output holds a part of the provider key:\n%s", out)
	}
}

func TestQualityEval_ShortFailureIsLoggedWhole(t *testing.T) {
	if out, want := failedRequestLog(t, "quota used up"), loggedCause("quota used up"); !strings.Contains(out, want) {
		t.Errorf("output lacks %s:\n%s", want, out)
	}
}
