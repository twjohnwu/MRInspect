package reviewer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/project"
)

type structuredFindingsProvider struct {
	prompts []string
}

func (p *structuredFindingsProvider) Generate(_ context.Context, prompt string, _ ai.GenerateOptions) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if strings.HasPrefix(prompt, "reflection") {
		return "REVIEW VALIDATED", nil
	}
	return "## Code Review\n## Findings\nNo findings.\n## Verdict\nApproved", nil
}

func (*structuredFindingsProvider) Name() string { return "structured-findings-fake" }

// TestStructuredFindings_ContractOnlyOnSinglePrompt verifies REQ-01 / S-01.
func TestStructuredFindings_ContractOnlyOnSinglePrompt(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}

	t.Run("single first attempt", func(t *testing.T) {
		const composerOutput = "COMPOSER-FULL-OUTPUT\nwith all review context"
		r, _ := newReviewerFixture(t, fakeComposer{prompt: composerOutput})
		provider := &fakeProvider{}
		r.ai = provider

		if _, err := r.generateReview(ctx, "diff --git a/a.go b/a.go", mr); err != nil {
			t.Fatalf("generateReview: %v", err)
		}
		if len(provider.prompts) != 1 {
			t.Fatalf("provider prompt count = %d, want 1", len(provider.prompts))
		}
		if !strings.HasPrefix(provider.prompts[0], composerOutput) {
			t.Errorf("first single prompt does not start with the full composer output: %q", provider.prompts[0])
		}
		if !strings.HasSuffix(provider.prompts[0], singleFindingsContract) {
			t.Errorf("first single prompt does not end with singleFindingsContract")
		}
	})

	t.Run("single retry attempt", func(t *testing.T) {
		provider := &sequencedProvider{responses: []string{
			"## Code Review\n## Findings\nFirst attempt.\n## Verdict\nRejected",
			"## Code Review\n## Findings\nSecond attempt.\n## Verdict\nApproved",
		}}
		validationCalls := 0
		v := configurableValidator{validateReviewContent: func(string) error {
			validationCalls++
			if validationCalls == 1 {
				return errors.New("reject first reply")
			}
			return nil
		}}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider
		r.validator = v
		r.cfg.Validation.AIRetryAttempts = 2

		if _, err := r.generateReview(ctx, "diff --git a/a.go b/a.go", mr); err != nil {
			t.Fatalf("generateReview: %v", err)
		}
		if len(provider.prompts) != 2 {
			t.Fatalf("provider prompt count = %d, want 2", len(provider.prompts))
		}
		if !strings.HasSuffix(provider.prompts[1], singleFindingsContract) {
			t.Errorf("second single prompt does not end with singleFindingsContract")
		}
	})

	t.Run("reflect prompt", func(t *testing.T) {
		provider := &structuredFindingsProvider{}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider

		if _, _, err := r.generateReviewForExplicitMode(ctx, EvalModeReflect, "diff --git a/a.go b/a.go", nil, mr); err != nil {
			t.Fatalf("generate reflect review: %v", err)
		}
		if len(provider.prompts) != 2 {
			t.Fatalf("provider prompt count = %d, want 2 including reflection", len(provider.prompts))
		}
		if !strings.HasPrefix(provider.prompts[1], "reflection") {
			t.Fatalf("second provider prompt is not the reflection prompt: %q", provider.prompts[1])
		}
		if !strings.HasSuffix(provider.prompts[1], singleFindingsContract) {
			t.Errorf("reflection prompt does not end with singleFindingsContract")
		}
	})

	t.Run("multi lane prompts omit contract", func(t *testing.T) {
		root := writeLaneFixture(t, []laneFixture{
			{id: "spec-conformance", enabled: true},
			{id: "code-diff", enabled: true},
		})
		provider := newModeRoutingProvider()
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider
		r.SetMultiLaneReviewPath(MultiLaneReviewPath{RepoRoot: root, ModelLimits: reviewerModelLimits()})

		if _, _, err := r.generateReviewForExplicitMode(ctx, EvalModeMulti, "diff --git a/a.go b/a.go", nil, mr); err != nil {
			t.Fatalf("generate multi review: %v", err)
		}
		provider.mu.Lock()
		prompts := append([]string(nil), provider.prompts...)
		provider.mu.Unlock()
		if len(prompts) < 2 {
			t.Fatalf("lane prompt count = %d, want at least 2", len(prompts))
		}
		for i, prompt := range prompts {
			if strings.Contains(prompt, findingsSeparator) {
				t.Errorf("lane prompt %d unexpectedly contains %q", i, findingsSeparator)
			}
		}
	})
}

const (
	singleTestFence      = "```"
	singleTestValidBlock = `{"laneId":"single","findings":[{"title":"valid finding","severity":"high","rationale":"why"}]}`
)

// singleTestReview is a markdown review that passes ValidateReviewContent and
// carries marker so a test can prove the review text survived.
func singleTestReview(marker string) string {
	return "## Code Review\n## Findings\n" + marker + "\n## Verdict\nApproved"
}

// singleTestTail renders a findings separator line followed by one fenced block.
func singleTestTail(body string) string {
	return "\n" + findingsSeparator + "\n" + singleTestFence + "json\n" + body + "\n" + singleTestFence
}

// singleTestFixture builds a single-mode reviewer that replies with the given
// raw responses in order, plus an INFO-level log recorder.
func singleTestFixture(t *testing.T, v configurableValidator, retryAttempts int, responses ...string) (*MRInspectReviewer, *fakeGitLab, *sequencedProvider, func() string) {
	t.Helper()
	r, gl := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
	provider := &sequencedProvider{responses: responses}
	r.ai = provider
	r.validator = v
	r.cfg.Validation.AIRetryAttempts = retryAttempts
	return r, gl, provider, installInfoLogRecorder(t, r)
}

// unavailableWarns decodes the Warn records whose message carries
// "structured findings unavailable".
func unavailableWarns(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var warns []map[string]any
	for _, line := range strings.Split(logs, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "structured findings unavailable") {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if level, _ := record["level"].(string); strings.EqualFold(level, "WARN") {
			warns = append(warns, record)
		}
	}
	return warns
}

// TestStructuredFindings_SingleParsesAndStrips verifies REQ-02 / S-02.
func TestStructuredFindings_SingleParsesAndStrips(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}
	block := `{"laneId":"single","findings":[` +
		`{"title":"first finding","severity":"high","rationale":"why one","file":"a.go","line":10},` +
		`{"title":"second finding","severity":"critical","rationale":"why two","file":"b.go","line":20}]}`
	reply := singleTestReview("S02-REVIEW-TEXT") + singleTestTail(block)
	r, gl, provider, logs := singleTestFixture(t, configurableValidator{}, 1, reply)

	content, _, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalModeSingle, "diff --git a/a.go b/a.go", nil, mr)
	if err != nil {
		t.Fatalf("generate single review: %v", err)
	}
	if err := r.postReviewWithFooter(ctx, content, ""); err != nil {
		t.Fatalf("post review: %v", err)
	}

	note := gl.lastNote(t)
	if !strings.Contains(note, "S02-REVIEW-TEXT") {
		t.Errorf("posted note lost the review text: %q", note)
	}
	if strings.Contains(note, findingsSeparator) {
		t.Errorf("posted note contains %q: %q", findingsSeparator, note)
	}
	if strings.Contains(note, `"laneId"`) {
		t.Errorf("posted note contains the findings JSON: %q", note)
	}
	if !status.findings.Available || status.findings.Partial {
		t.Errorf("findings available=%v partial=%v, want true/false", status.findings.Available, status.findings.Partial)
	}
	want := []struct {
		title, file, severity string
		line                  int
	}{
		{"first finding", "a.go", "high", 10},
		{"second finding", "b.go", "medium", 20},
	}
	if len(status.findings.Findings) != len(want) {
		t.Fatalf("findings count = %d, want %d", len(status.findings.Findings), len(want))
	}
	for i, w := range want {
		got := status.findings.Findings[i]
		if got.Title != w.title || got.File != w.file || string(got.Severity) != w.severity {
			t.Errorf("finding %d = {%q %q %q}, want {%q %q %q}", i, got.Title, got.File, got.Severity, w.title, w.file, w.severity)
		}
		if got.Line == nil || *got.Line != w.line {
			t.Errorf("finding %d line = %v, want %d", i, got.Line, w.line)
		}
		if len(got.ReportedBy) != 1 || got.ReportedBy[0] != "single" {
			t.Errorf("finding %d ReportedBy = %v, want [single]", i, got.ReportedBy)
		}
	}
	if warns := unavailableWarns(t, logs()); len(warns) != 0 {
		t.Errorf("unexpected structured findings unavailable warns: %v", warns)
	}
	if provider.calls != 1 {
		t.Errorf("Generate calls = %d, want 1", provider.calls)
	}
}

// TestStructuredFindings_SingleKeepsFullTextWhenNotSplit verifies REQ-02 / S-03,
// one row per S-03 row of the spec decision table "single 回覆的處理", in order.
func TestStructuredFindings_SingleKeepsFullTextWhenNotSplit(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}
	sep := findingsSeparator
	fence := singleTestFence
	valid := singleTestValidBlock

	cases := []struct {
		name   string
		marker string
		tail   string
		reason string
	}{
		{"no separator", "ROW-NO-SEPARATOR", "\n" + fence + "json\n" + valid + "\n" + fence, "no_separator"},
		{"two separators", "ROW-TWO-SEPARATORS", singleTestTail(valid) + "\n" + sep, "multiple_separators"},
		{"text after fence", "ROW-TEXT-AFTER-FENCE", singleTestTail(valid) + "\ntrailing prose", "bad_fence"},
		{"two fenced blocks", "ROW-TWO-FENCES", singleTestTail(valid) + "\n" + fence + "json\n" + valid + "\n" + fence, "bad_fence"},
		{"object then text", "ROW-OBJECT-THEN-TEXT", singleTestTail(valid + "\ntrailing prose"), "invalid_json"},
		{"array of objects", "ROW-JSON-ARRAY", singleTestTail("[" + valid + "]"), "invalid_json"},
		{"wrong laneId", "ROW-WRONG-LANE", singleTestTail(`{"laneId":"multi","findings":[]}`), "parse_failed"},
	}
	if len(cases) != 7 {
		t.Fatalf("case count = %d, want the 7 S-03 rows", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := singleTestReview(tc.marker) + tc.tail
			r, gl, provider, logs := singleTestFixture(t, configurableValidator{}, 1, reply)

			content, _, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalModeSingle, "diff --git a/a.go b/a.go", nil, mr)
			if err != nil {
				t.Fatalf("generate single review: %v", err)
			}
			if err := r.postReviewWithFooter(ctx, content, ""); err != nil {
				t.Fatalf("post review: %v", err)
			}

			note := gl.lastNote(t)
			if !strings.Contains(note, tc.marker) {
				t.Errorf("posted note lost marker %q", tc.marker)
			}
			wantNote := ReviewNoteMarker + "\n" + r.validator.SanitizeInput(r.cleanResponse(reply))
			if note != wantNote {
				t.Errorf("posted note = %q, want the full cleaned reply %q", note, wantNote)
			}
			if status.findings.Available {
				t.Errorf("findings available = true, want false")
			}
			allLogs := logs()
			warns := unavailableWarns(t, allLogs)
			if len(warns) != 1 {
				t.Fatalf("structured findings unavailable warns = %d, want 1", len(warns))
			}
			if got := warns[0]["reason"]; got != tc.reason {
				t.Errorf("warn reason = %v, want %q", got, tc.reason)
			}
			if strings.Contains(allLogs, tc.marker) {
				t.Errorf("log records contain marker %q", tc.marker)
			}
			if provider.calls != 1 {
				t.Errorf("Generate calls = %d, want 1", provider.calls)
			}
		})
	}
}

// TestStructuredFindings_RetryUsesAdoptedAttempt verifies REQ-02 / S-04.
func TestStructuredFindings_RetryUsesAdoptedAttempt(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}
	block := func(title string) string {
		return `{"laneId":"single","findings":[{"title":"` + title + `","severity":"high","rationale":"why"}]}`
	}
	first := singleTestReview("S04-REJECTED-ATTEMPT") + singleTestTail(block("first"))
	second := singleTestReview("S04-ADOPTED-ATTEMPT") + singleTestTail(block("second"))
	v := configurableValidator{validateReviewContent: func(content string) error {
		if strings.Contains(content, "S04-REJECTED-ATTEMPT") {
			return errors.New("reject first reply")
		}
		return nil
	}}
	r, gl, provider, _ := singleTestFixture(t, v, 2, first, second)

	content, _, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalModeSingle, "diff --git a/a.go b/a.go", nil, mr)
	if err != nil {
		t.Fatalf("generate single review: %v", err)
	}
	if err := r.postReviewWithFooter(ctx, content, ""); err != nil {
		t.Fatalf("post review: %v", err)
	}

	note := gl.lastNote(t)
	if !strings.Contains(note, "S04-ADOPTED-ATTEMPT") || strings.Contains(note, "S04-REJECTED-ATTEMPT") {
		t.Errorf("posted note is not the second attempt's review text: %q", note)
	}
	if !status.findings.Available {
		t.Fatalf("findings available = false, want true")
	}
	if len(status.findings.Findings) != 1 || status.findings.Findings[0].Title != "second" {
		t.Errorf("findings = %+v, want exactly one titled second", status.findings.Findings)
	}
	if provider.calls != 2 {
		t.Errorf("Generate calls = %d, want 2", provider.calls)
	}
}

// reflectScriptedProvider replays outcomes in order; an outcome with err set
// makes that Generate call fail.
type reflectScriptedProvider struct {
	outcomes []reflectOutcome
	calls    int
}

type reflectOutcome struct {
	reply string
	err   error
}

func (p *reflectScriptedProvider) Generate(_ context.Context, _ string, _ ai.GenerateOptions) (string, error) {
	if p.calls >= len(p.outcomes) {
		return "", errors.New("reflectScriptedProvider: unscripted Generate call")
	}
	o := p.outcomes[p.calls]
	p.calls++
	return o.reply, o.err
}

func (*reflectScriptedProvider) Name() string { return "reflect-scripted-fake" }

// reflectFailingProjects reports an available projects directory whose profile
// cannot be loaded, so reflection is skipped.
type reflectFailingProjects struct{}

func (reflectFailingProjects) IsAvailable() bool { return true }
func (reflectFailingProjects) LoadProfile(string, string) (project.LoadedProject, error) {
	return project.LoadedProject{}, errors.New("profile load failed")
}

// TestStructuredFindings_ReflectFollowsAdoptedText verifies REQ-03 / S-05.
func TestStructuredFindings_ReflectFollowsAdoptedText(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}
	block := func(title, rationale string) string {
		return `{"laneId":"single","findings":[{"title":"` + title + `","severity":"high","rationale":"` + rationale + `"}]}`
	}
	firstReply := singleTestReview("S05-FIRST-TEXT") + singleTestTail(block("first", "why"))
	secondTail := singleTestTail(block("second", "why"))
	// A revision that fails validation still carries a valid tail so that a
	// wrong adoption of its findings would show up as the title `second`.
	rejectedReply := singleTestReview("S05-REJECTED-TEXT") + secondTail
	v := configurableValidator{validateReviewContent: func(content string) error {
		if strings.Contains(content, "S05-REJECTED-TEXT") {
			return errors.New("reject revision")
		}
		return nil
	}}

	cases := []struct {
		name          string
		second        reflectOutcome
		projectsFail  bool
		wantText      string // marker the adopted review text must carry
		notText       string // marker the adopted review text must not carry
		wantAvailable bool
		wantTitle     string // "" when the row expects no findings title
		wantCalls     int
		wantNoWarn    bool
	}{
		{
			name:          "validated, no separator",
			second:        reflectOutcome{reply: "REVIEW VALIDATED"},
			wantText:      "S05-FIRST-TEXT",
			wantAvailable: true, wantTitle: "first", wantCalls: 2, wantNoWarn: true,
		},
		{
			name:          "validated, followed by a valid tail",
			second:        reflectOutcome{reply: "REVIEW VALIDATED" + secondTail},
			wantText:      "S05-FIRST-TEXT",
			wantAvailable: true, wantTitle: "first", wantCalls: 2,
		},
		{
			name:          "valid revision with findings",
			second:        reflectOutcome{reply: singleTestReview("S05-SECOND-TEXT") + secondTail},
			wantText:      "S05-SECOND-TEXT",
			notText:       "S05-FIRST-TEXT",
			wantAvailable: true, wantTitle: "second", wantCalls: 2,
		},
		{
			name:          "valid revision without separator",
			second:        reflectOutcome{reply: singleTestReview("S05-SECOND-TEXT")},
			wantText:      "S05-SECOND-TEXT",
			notText:       "S05-FIRST-TEXT",
			wantAvailable: false, wantCalls: 2,
		},
		{
			name:          "rationale mentions REVIEW VALIDATED",
			second:        reflectOutcome{reply: singleTestReview("S05-SECOND-TEXT") + singleTestTail(block("second", "REVIEW VALIDATED"))},
			wantText:      "S05-SECOND-TEXT",
			notText:       "S05-FIRST-TEXT",
			wantAvailable: true, wantTitle: "second", wantCalls: 2,
		},
		{
			name:          "revision fails ValidateReviewContent",
			second:        reflectOutcome{reply: rejectedReply},
			wantText:      "S05-FIRST-TEXT",
			notText:       "S05-REJECTED-TEXT",
			wantAvailable: true, wantTitle: "first", wantCalls: 2,
		},
		{
			name:          "second call errors",
			second:        reflectOutcome{err: errors.New("reflection provider unavailable")},
			wantText:      "S05-FIRST-TEXT",
			wantAvailable: true, wantTitle: "first", wantCalls: 2,
		},
		{
			name:          "project load fails, no reflection",
			second:        reflectOutcome{reply: singleTestReview("S05-SECOND-TEXT") + secondTail},
			projectsFail:  true,
			wantText:      "S05-FIRST-TEXT",
			notText:       "S05-SECOND-TEXT",
			wantAvailable: true, wantTitle: "first", wantCalls: 1,
		},
	}
	if len(cases) != 8 {
		t.Fatalf("case count = %d, want the 8 S-05 rows", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
			provider := &reflectScriptedProvider{outcomes: []reflectOutcome{{reply: firstReply}, tc.second}}
			r.ai = provider
			r.validator = v
			r.cfg.SelfReflection = true
			if tc.projectsFail {
				r.projects = reflectFailingProjects{}
			}
			logs := installInfoLogRecorder(t, r)

			content, _, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalModeReflect, "diff --git a/a.go b/a.go", nil, mr)
			if err != nil {
				t.Fatalf("generate reflect review: %v", err)
			}

			if !strings.Contains(content, tc.wantText) {
				t.Errorf("adopted review text lacks %q: %q", tc.wantText, content)
			}
			if tc.notText != "" && strings.Contains(content, tc.notText) {
				t.Errorf("adopted review text carries %q: %q", tc.notText, content)
			}
			if strings.Contains(content, findingsSeparator) {
				t.Errorf("adopted review text still contains the findings separator: %q", content)
			}
			if status.findings.Available != tc.wantAvailable {
				t.Errorf("findings available = %t, want %t", status.findings.Available, tc.wantAvailable)
			}
			switch {
			case tc.wantTitle != "":
				if len(status.findings.Findings) != 1 || status.findings.Findings[0].Title != tc.wantTitle {
					t.Errorf("findings = %+v, want exactly one titled %q", status.findings.Findings, tc.wantTitle)
				}
			case len(status.findings.Findings) != 0:
				t.Errorf("findings = %+v, want none when unavailable", status.findings.Findings)
			}
			if provider.calls != tc.wantCalls {
				t.Errorf("Generate calls = %d, want %d", provider.calls, tc.wantCalls)
			}
			if tc.wantNoWarn {
				if warns := unavailableWarns(t, logs()); len(warns) != 0 {
					t.Errorf("got %d structured findings unavailable Warn(s), want none: %v", len(warns), warns)
				}
			}
		})
	}
}
