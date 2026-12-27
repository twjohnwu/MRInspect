package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/lane"
	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
	"mrinspect/internal/qualityeval"
	"mrinspect/internal/reviewer"
)

// commandScenario is where the subcommands of one test run: the dump fixture, a
// counting proxy, and every run made, so that all output can be searched.
type commandScenario struct {
	dumpScenario
	runs []helperRun
}

func newCommandScenario(t *testing.T) *commandScenario {
	t.Helper()
	s := &commandScenario{dumpScenario: dumpScenario{root: t.TempDir(), proxy: newCountingProxy(t)}}
	s.work = filepath.Join(s.root, "work")
	writeTree(t, s.work, dumpFixture())
	for _, dir := range []string{"home", "tmp"} {
		if err := os.Mkdir(filepath.Join(s.root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// run is runHelper with stdin, in the fixture's working directory.
func (s *commandScenario) run(t *testing.T, stdin string, args ...string) helperRun {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), helperPath, args...)
	cmd.Dir = s.work
	cmd.Env = s.childEnv(true)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the helper: %v", err)
	}
	run := helperRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.Bytes(), stderr: stderr.Bytes()}
	s.runs = append(s.runs, run)
	return run
}

// oneObject asserts that run exited 0 and printed one line holding a JSON object
// with exactly the keys, and returns that object.
func oneObject(t *testing.T, run helperRun, keys ...string) map[string]json.RawMessage {
	t.Helper()
	if run.code != 0 {
		t.Fatalf("exit code %d, want 0; stderr: %s", run.code, run.stderr)
	}
	return lineObject(t, run.stdout, keys...)
}

// lineObject is oneObject without the exit code.
func lineObject(t *testing.T, stdout []byte, keys ...string) map[string]json.RawMessage {
	t.Helper()
	if bytes.Count(stdout, []byte("\n")) != 1 || !bytes.HasSuffix(stdout, []byte("\n")) {
		t.Fatalf("stdout is not exactly one line: %q", stdout)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(stdout, &object); err != nil {
		t.Fatalf("stdout %q: %v", stdout, err)
	}
	slices.Sort(keys)
	if got := slices.Sorted(maps.Keys(object)); !slices.Equal(got, keys) {
		t.Fatalf("stdout has the keys %q, want %q", got, keys)
	}
	return object
}

// sameJSON asserts that got and want encode the same JSON value.
func sameJSON(t *testing.T, what string, got json.RawMessage, want any) {
	t.Helper()
	encoded := encodeJSON(t, want)
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s: %q: %v", what, got, err)
	}
	if err := json.Unmarshal([]byte(encoded), &wantValue); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("%s = %s, want %s", what, got, encoded)
	}
}

func encodeJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// laneReply is a lane response holding the findings.
func laneReply(t *testing.T, id string, findings ...lane.Finding) string {
	t.Helper()
	body := encodeJSON(t, map[string]any{"laneId": id, "findings": append([]lane.Finding{}, findings...)})
	return "```json\n" + body + "\n```"
}

func atLine(file string, line int, severity lane.Severity, category string) lane.Finding {
	return lane.Finding{
		Title: "title " + strconv.Itoa(line), Severity: severity, Rationale: "because",
		File: file, Line: &line, Category: category,
	}
}

// scriptedProvider answers each enabled lane with its reply. A lane without one
// gets an error.
type scriptedProvider map[string]string

func (p scriptedProvider) Name() string { return "scripted" }

func (p scriptedProvider) Generate(_ context.Context, prompt string, _ ai.GenerateOptions) (string, error) {
	for _, id := range enabledLanes {
		if reply, ok := p[id]; ok && strings.Contains(prompt, "Current lane ID: "+id+"\n") {
			return reply, nil
		}
	}
	return "", errors.New("scripted failure")
}

// goEval is what the production quality eval makes of the scripted replies.
type goEval struct {
	cases    []qualityeval.Case
	provider string
	model    string
	settings qualityeval.InputSettings
	result   qualityeval.RunResult
	outcome  qualityeval.ReviewOutcome // of the last review sent
}

// runGoEval runs qualityeval.Run in multi mode in the current directory on the
// case with caseID, or on every case when it is empty.
func (s *commandScenario) runGoEval(t *testing.T, provider ai.Provider, caseID, statePath string, runs int) goEval {
	t.Helper()
	setEnvironment(t, s.baseEnv(true))
	cfg, err := config.LoadForEval()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cases, err := qualityeval.LoadCasesWithConfig(&cfg, "eval/quality-cases.yaml", "eval/quality-cases")
	if err != nil {
		t.Fatalf("load cases: %v", err)
	}
	if caseID != "" {
		cases = slices.DeleteFunc(cases, func(c qualityeval.Case) bool { return c.ID != caseID })
	}
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)
	pacer := qualityeval.NewPacer(0, time.Now, func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	e := goEval{
		cases:    cases,
		provider: string(cfg.AIProvider),
		model:    cfg.Providers[cfg.AIProvider].Model,
		settings: qualityeval.SettingsFromConfig(cfg),
	}
	e.result, err = qualityeval.Run(t.Context(), qualityeval.RunDeps{
		Review: func(ctx context.Context, c qualityeval.Case, mode string) (qualityeval.ReviewOutcome, error) {
			out, err := qualityeval.ReviewOnce(ctx, qualityeval.ReviewDeps{
				Cfg: &cfg, Provider: provider, ProjectsDir: cfg.Projects.Directory, Pacer: pacer, Logger: log,
			}, c, mode)
			e.outcome = out
			return out, err
		},
		StatePath:   statePath,
		Provider:    e.provider,
		Model:       e.model,
		Settings:    e.settings,
		ProjectsDir: cfg.Projects.Directory,
		Runs:        runs,
		Now:         time.Now,
		Logger:      log,
	}, cases, []string{multiMode})
	if err != nil {
		t.Fatalf("quality eval: %v", err)
	}
	return e
}

// TestCommands_InputAndOutput covers REQ-02 / S-02: parse, merge, score and
// replay take their input, print and exit as the Go functions they reuse would
// have it, without a connection and without showing the key.
func TestCommands_InputAndOutput(t *testing.T) {
	s := newCommandScenario(t)
	t.Chdir(s.work)

	t.Run("parse", s.checkParse)
	t.Run("merge", s.checkMerge)
	t.Run("score", s.checkScore)
	t.Run("replay", s.checkReplay)

	if n := s.proxy.connections(t); n != 0 {
		t.Errorf("the helper made %d connections, want 0", n)
	}
	for i, run := range s.runs {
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

// wantUsageError asserts the outcome of input that is not in the wanted form.
func wantUsageError(t *testing.T, what string, run helperRun) {
	t.Helper()
	if run.code != exitUsage || len(run.stdout) != 0 {
		t.Errorf("%s: exit code %d, stdout %q; want %d and nothing", what, run.code, run.stdout, exitUsage)
	}
}

func (s *commandScenario) checkParse(t *testing.T) {
	valid := laneReply(t, "alpha", atLine(fixtureFile, 11, lane.SeverityHigh, "correctness"))
	for _, c := range []struct {
		name, reply string
		ok          bool
	}{
		{name: "a valid reply", reply: valid, ok: true},
		{name: "another lane id", reply: laneReply(t, "gamma")},
		{name: "no JSON", reply: "I found nothing to report."},
		{name: "no finding", reply: laneReply(t, "alpha"), ok: true},
	} {
		run := s.run(t, encodeJSON(t, map[string]string{"lane": "alpha", "reply": c.reply}), "parse")
		if !c.ok {
			got := oneObject(t, run, "ok", "reason")
			sameJSON(t, c.name+": ok", got["ok"], false)
			var reason string
			if err := json.Unmarshal(got["reason"], &reason); err != nil || reason == "" {
				t.Errorf("%s: reason = %s, want a non-empty string", c.name, got["reason"])
			}
			continue
		}
		parsed, err := lane.Parse(c.reply, lane.ParseLimits{
			MaxResponseBytes: lane.DefaultMaxResponseBytes,
			MaxFindings:      lane.DefaultMaxFindings,
			MaxJSONDepth:     lane.DefaultMaxJSONDepth,
			MaxFieldChars:    lane.DefaultMaxFieldChars,
		})
		if err != nil {
			t.Fatalf("fixture: %s: %v", c.name, err)
		}
		got := oneObject(t, run, "ok", "findings")
		sameJSON(t, c.name+": ok", got["ok"], true)
		sameJSON(t, c.name+": findings", got["findings"], parsed.Findings)
	}

	wantUsageError(t, "stdin that is not JSON", s.run(t, "not JSON", "parse"))
	wantUsageError(t, "an empty object", s.run(t, `{}`, "parse"))
	wantUsageError(t, "no reply", s.run(t, `{"lane":"alpha"}`, "parse"))
}

// mergeInput is the stdin of merge.
type mergeInput struct {
	LaneOrder []string     `json:"lane_order"`
	Results   []mergeEntry `json:"results"`
}

type mergeEntry struct {
	Lane     string         `json:"lane"`
	Findings []lane.Finding `json:"findings"`
}

func (s *commandScenario) checkMerge(t *testing.T) {
	// The é of the long path holds bytes 512 and 513, so the cut at 512 falls
	// inside it and the whole character goes.
	cut := strings.Repeat("a", 511)
	long := cut + "é.go"
	controlled := "src/\x01bad\u202e\nname\t.go"

	input := mergeInput{
		LaneOrder: []string{"beta", "alpha", "delta"},
		Results: []mergeEntry{
			{Lane: "beta", Findings: []lane.Finding{
				atLine("src/shared.go", 20, lane.SeverityLow, "security"),
				atLine(controlled, 3, lane.SeverityMedium, "style"),
			}},
			{Lane: "alpha", Findings: []lane.Finding{
				atLine("a/src/shared.go", 21, lane.SeverityHigh, "security"),
				atLine(long, 7, lane.SeverityLow, "testing"),
				{Title: "no place", Severity: lane.SeverityLow, Rationale: "because"},
			}},
		},
	}
	reversed := mergeInput{LaneOrder: input.LaneOrder, Results: slices.Clone(input.Results)}
	slices.Reverse(reversed.Results)

	first := s.run(t, encodeJSON(t, input), "merge")
	got := oneObject(t, first, "merged", "findings")
	second := s.run(t, encodeJSON(t, reversed), "merge")
	oneObject(t, second, "merged", "findings")
	if !bytes.Equal(first.stdout, second.stdout) {
		t.Errorf("the order of the results changed the output from %s to %s", first.stdout, second.stdout)
	}

	// input.Results is in lane order already.
	var results []lane.LaneResult
	for _, r := range input.Results {
		results = append(results, lane.LaneResult{LaneID: r.Lane, Findings: r.Findings})
	}
	merged := lane.Merge(input.LaneOrder, results)
	sameJSON(t, "merged", got["merged"], merged)

	// The state file form: the item strings of the review tool, the path cut.
	want := []qualityeval.Finding{}
	for _, item := range mcpserver.ToItems(reviewer.BlockFindings(reviewer.FindingsResult{Findings: merged})) {
		file := item.File
		switch file {
		case long:
			file = cut
		case controlled:
			t.Fatalf("fixture: the control characters are still in %q", file)
		}
		want = append(want, qualityeval.Finding{File: file, Line: item.Line, EndLine: item.EndLine, Severity: item.Severity})
	}
	for _, file := range []string{"src/badname.go", cut} {
		if !slices.ContainsFunc(want, func(f qualityeval.Finding) bool { return f.File == file }) {
			t.Fatalf("fixture: no finding has the path %q", file)
		}
	}
	sameJSON(t, "findings", got["findings"], want)

	// b1 is in one cluster with a1 or with a2, depending on which lane is merged
	// first, so only the sort by lane_order hides the order of the results.
	titled := func(title string) lane.Finding {
		f := atLine("x.go", 5, lane.SeverityLow, "security")
		f.Title = title
		return f
	}
	a := mergeEntry{Lane: "a", Findings: []lane.Finding{titled("a1"), titled("a2")}}
	b := mergeEntry{Lane: "b", Findings: []lane.Finding{titled("b1")}}
	order := []string{"a", "b"}
	forward := s.run(t, encodeJSON(t, mergeInput{LaneOrder: order, Results: []mergeEntry{a, b}}), "merge")
	oneObject(t, forward, "merged", "findings")
	backward := s.run(t, encodeJSON(t, mergeInput{LaneOrder: order, Results: []mergeEntry{b, a}}), "merge")
	oneObject(t, backward, "merged", "findings")
	if !bytes.Equal(forward.stdout, backward.stdout) {
		t.Errorf("the order of colliding results changed the output from %s to %s", forward.stdout, backward.stdout)
	}

	none := oneObject(t, s.run(t, `{"lane_order":["alpha"],"results":[]}`, "merge"), "merged", "findings")
	sameJSON(t, "merged of no result", none["merged"], []any{})
	sameJSON(t, "findings of no result", none["findings"], []any{})

	wantUsageError(t, "stdin that is not JSON", s.run(t, "not JSON", "merge"))
	wantUsageError(t, "an empty object", s.run(t, `{}`, "merge"))
	wantUsageError(t, "no results", s.run(t, `{"lane_order":["alpha"]}`, "merge"))
	wantUsageError(t, "a lane that is not in lane_order",
		s.run(t, `{"lane_order":["alpha"],"results":[{"lane":"beta","findings":[]}]}`, "merge"))
}

// scriptedReplies is one reply per enabled lane, each with its own finding.
func scriptedReplies(t *testing.T) scriptedProvider {
	t.Helper()
	return scriptedProvider{
		"alpha": laneReply(t, "alpha", atLine(fixtureFile, 11, lane.SeverityHigh, "correctness")),
		"gamma": laneReply(t, "gamma", atLine("testdata/quality-fixture/beta.go", 30, lane.SeverityLow, "style")),
	}
}

// withoutTime drops the header line of a report that says when it was written.
func withoutTime(t *testing.T, report string) string {
	t.Helper()
	lines := strings.Split(report, "\n")
	kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		return strings.HasPrefix(line, "- 時間（UTC）：")
	})
	if len(kept) != len(lines)-1 {
		t.Fatalf("the report does not have one time line: %q", report)
	}
	return strings.Join(kept, "\n")
}

func (s *commandScenario) checkScore(t *testing.T) {
	full := filepath.Join(s.root, "full", "state.jsonl")
	short := filepath.Join(s.root, "short", "state.jsonl")
	for _, path := range []string{full, short} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := s.runGoEval(t, scriptedReplies(t), "", full, qualityeval.RunsPerCase)
	state, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(strings.TrimSuffix(string(state), "\n"), "\n")
	if len(lines) != len(dumpCases)*qualityeval.RunsPerCase {
		t.Fatalf("fixture: the state file has %d lines", len(lines))
	}
	shortState := strings.Join(lines[:len(lines)-1], "")
	if err := os.WriteFile(short, []byte(shortState), 0o600); err != nil {
		t.Fatal(err)
	}
	want := qualityeval.BuildReport(qualityeval.ReportInput{
		Cases:  e.cases,
		Modes:  []string{multiMode},
		Runs:   qualityeval.RunsPerCase,
		Result: e.result,
		Header: qualityeval.ReportHeader(e.provider, e.model, e.settings),
		Now:    time.Now(),
	})
	if !want.Complete {
		t.Fatalf("fixture: the eval is not complete: %s", want.Markdown)
	}

	report := filepath.Join(filepath.Dir(full), "report.md")
	run := s.run(t, "", "score", full, report)
	if run.code != 0 || len(run.stdout) != 0 {
		t.Fatalf("score: exit code %d, stdout %q; want 0 and nothing; stderr: %s", run.code, run.stdout, run.stderr)
	}
	if !bytes.Contains(run.stderr, []byte(report)) {
		t.Errorf("score: stderr does not name %s: %s", report, run.stderr)
	}
	tree := readTree(t, filepath.Dir(full))
	if got := slices.Sorted(maps.Keys(tree)); !slices.Equal(got, []string{"report.md", "state.jsonl"}) {
		t.Fatalf("score left %q", got)
	}
	if got, want := withoutTime(t, tree["report.md"]), withoutTime(t, want.Markdown); got != want {
		t.Errorf("report = %q, want %q", got, want)
	}
	if tree["state.jsonl"] != string(state) {
		t.Error("score changed the complete state file")
	}

	report = filepath.Join(filepath.Dir(short), "report.md")
	run = s.run(t, "", "score", short, report)
	if run.code != exitFailure || len(run.stdout) != 0 {
		t.Errorf("score of a missing run: exit code %d, stdout %q; want %d and nothing; stderr: %s",
			run.code, run.stdout, exitFailure, run.stderr)
	}
	tree = readTree(t, filepath.Dir(short))
	if got := slices.Sorted(maps.Keys(tree)); !slices.Equal(got, []string{"report.incomplete.md", "state.jsonl"}) {
		t.Fatalf("score of a missing run left %q", got)
	}
	if mark := "INCOMPLETE 要求 6 次，完成 5 次，未完成 1 次"; !strings.Contains(tree["report.incomplete.md"], mark) {
		t.Errorf("the incomplete report lacks %q: %s", mark, tree["report.incomplete.md"])
	}
	if tree["state.jsonl"] != shortState {
		t.Error("score changed the incomplete state file")
	}

	// A report path that is the state file is refused.
	same := filepath.Join(s.root, "same", "state.jsonl")
	writeTree(t, filepath.Dir(same), map[string]string{"state.jsonl": string(state)})
	run = s.run(t, "", "score", same, same)
	if run.code == 0 {
		t.Error("score onto the state file: exit code 0, want non-zero")
	}
	if readTree(t, filepath.Dir(same))["state.jsonl"] != string(state) {
		t.Error("score onto the state file changed it")
	}

	absent := filepath.Join(s.root, "absent")
	if err := os.Mkdir(absent, 0o700); err != nil {
		t.Fatal(err)
	}
	run = s.run(t, "", "score", filepath.Join(absent, "state.jsonl"), filepath.Join(absent, "report.md"))
	if run.code == 0 {
		t.Error("score without a state file: exit code 0, want non-zero")
	}
	if left := readTree(t, absent); len(left) != 0 {
		t.Errorf("score without a state file wrote %q", slices.Sorted(maps.Keys(left)))
	}
}

// replayKeys are the keys of the line replay prints.
var replayKeys = []string{"complete", "reason", "line", "findings"}

// replay runs replay and asserts that it left the working directory as it was:
// its state file belongs in a temporary directory.
func (s *commandScenario) replay(t *testing.T, caseID, repliesDir string) helperRun {
	t.Helper()
	before := readTree(t, s.work)
	run := s.run(t, "", "replay", caseID, repliesDir)
	if after := readTree(t, s.work); !maps.Equal(before, after) {
		t.Errorf("replay changed the working directory from %q to %q",
			slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
	}
	return run
}

func (s *commandScenario) checkReplay(t *testing.T) {
	const caseID = "case-first-name"
	replies := scriptedReplies(t)
	dirOf := func(name string, files map[string]string) string {
		dir := filepath.Join(s.root, "replies", name)
		writeTree(t, dir, files)
		return dir
	}

	// Every reply is valid.
	e := s.runGoEval(t, replies, caseID, filepath.Join(s.root, "replay-state.jsonl"), 1)
	if !e.outcome.Complete || len(e.outcome.Findings) != 2 {
		t.Fatalf("fixture: the eval gave %+v", e.outcome)
	}
	state, err := os.ReadFile(filepath.Join(s.root, "replay-state.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var want, line map[string]any
	if err := json.Unmarshal(state, &want); err != nil {
		t.Fatalf("fixture: state line: %v", err)
	}
	run := s.replay(t, caseID,
		dirOf("valid", map[string]string{"alpha.txt": replies["alpha"], "gamma.txt": replies["gamma"]}))
	got := oneObject(t, run, replayKeys...)
	sameJSON(t, "complete", got["complete"], true)
	sameJSON(t, "reason", got["reason"], "")
	sameJSON(t, "findings", got["findings"], e.outcome.Findings)
	if err := json.Unmarshal(got["line"], &line); err != nil || len(line) != 9 {
		t.Fatalf("line = %s, want an object of 9 fields", got["line"])
	}
	written, _ := line["time"].(string)
	if _, err := time.Parse(time.RFC3339, written); err != nil {
		t.Errorf("line.time = %q, want an RFC 3339 time", written)
	}
	delete(line, "time")
	delete(want, "time")
	if !reflect.DeepEqual(line, want) {
		t.Errorf("line = %v, want %v", line, want)
	}

	// The provider fails for one lane. The exit code of an incomplete replay is
	// not specified, so only the line is read.
	e = s.runGoEval(t, scriptedProvider{"alpha": replies["alpha"]}, caseID,
		filepath.Join(s.root, "failed-state.jsonl"), 1)
	if e.outcome.Complete || len(e.outcome.Findings) != 1 {
		t.Fatalf("fixture: the eval with a failing lane gave %+v", e.outcome)
	}
	run = s.replay(t, caseID,
		dirOf("failed", map[string]string{"alpha.txt": replies["alpha"], "gamma.error": "provider error"}))
	got = lineObject(t, run.stdout, replayKeys...)
	sameJSON(t, "complete with a failed lane", got["complete"], false)
	sameJSON(t, "reason with a failed lane", got["reason"], e.outcome.Reason)
	sameJSON(t, "line with a failed lane", got["line"], nil)
	sameJSON(t, "findings with a failed lane", got["findings"], e.outcome.Findings)

	// A lane has neither file.
	run = s.run(t, "", "replay", caseID, dirOf("missing", map[string]string{"alpha.txt": replies["alpha"]}))
	if run.code == 0 || len(run.stdout) != 0 {
		t.Errorf("replay without a file for a lane: exit code %d, stdout %q; want non-zero and nothing", run.code, run.stdout)
	}

	// A lane that names a resource set nobody declares makes the helper log: the
	// log goes to stderr, and stdout still holds the line alone. This changes the
	// fixture, so it comes last.
	const selector = "no-such-set"
	writeTree(t, s.work, map[string]string{"projects/lanes.yaml": "lanes:\n" +
		strings.Replace(laneDecl("alpha", true, ""), "sets: []", "sets: ["+selector+"]", 1) +
		laneDecl("beta", false, "")})
	run = s.replay(t, caseID,
		dirOf("logged", map[string]string{"alpha.txt": replies["alpha"], "gamma.txt": replies["gamma"]}))
	oneObject(t, run, replayKeys...)
	if !bytes.Contains(run.stderr, []byte(selector)) {
		t.Errorf("replay with an unknown resource set: stderr does not name %s: %s", selector, run.stderr)
	}
}
