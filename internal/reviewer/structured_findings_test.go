package reviewer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/gitlab"
	"mrinspect/internal/lane"
	"mrinspect/internal/project"
	"mrinspect/internal/rag"
	"mrinspect/internal/rag/resources"
	"mrinspect/internal/testfake"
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

// singleTestBlockTitled is a valid single-lane payload whose finding title is
// title, so a second marker can sit inside the content after the separator.
func singleTestBlockTitled(title string) string {
	return `{"laneId":"single","findings":[{"title":"` + title + `","severity":"high","rationale":"why"}]}`
}

// TestStructuredFindings_SingleKeepsFullTextWhenNotSplit verifies REQ-02 / S-03,
// one row per S-03 row of the spec decision table "single 回覆的處理", in order.
func TestStructuredFindings_SingleKeepsFullTextWhenNotSplit(t *testing.T) {
	ctx := context.Background()
	mr := gitlab.MergeRequest{IID: 7, Title: "Structured findings"}
	sep := findingsSeparator
	fence := singleTestFence

	cases := []struct {
		name        string
		marker      string
		second      string // marker inside the content after the separator; empty when none
		tail        func(second string) string
		fullText    bool // true: the whole raw reply is posted; false: only the text before the separator
		reason      string
		tailDropped bool
	}{
		{"no separator", "ROW-NO-SEPARATOR", "", func(string) string {
			return "\n" + fence + "json\n" + singleTestValidBlock + "\n" + fence
		}, true, "no_separator", false},
		{"two separators", "ROW-TWO-SEPARATORS", "ROW-TWO-SEPARATORS-TAIL", func(s string) string {
			return singleTestTail(singleTestBlockTitled(s)) + "\n" + sep
		}, true, "multiple_separators", false},
		{"text after separator, no fence", "ROW-PROSE-AFTER-SEP", "ROW-PROSE-AFTER-SEP-TAIL", func(s string) string {
			return "\n" + sep + "\nplain prose " + s
		}, true, "bad_fence", false},
		{"separator is last line", "ROW-SEP-LAST", "", func(string) string {
			return "\n" + sep
		}, false, "bad_fence", true},
		{"truncated JSON, no closing fence", "ROW-TRUNCATED", "ROW-TRUNCATED-TAIL", func(s string) string {
			return "\n" + sep + "\n" + fence + "json\n" + `{"laneId":"single","findings":[{"title":"` + s
		}, false, "bad_fence", true},
		{"text after fenced block", "ROW-TEXT-AFTER-FENCE", "ROW-TEXT-AFTER-FENCE-TAIL", func(s string) string {
			return singleTestTail(singleTestValidBlock) + "\ntrailing prose " + s
		}, false, "bad_fence", true},
		{"two fenced blocks", "ROW-TWO-FENCES", "ROW-TWO-FENCES-TAIL", func(s string) string {
			return singleTestTail(singleTestValidBlock) + "\n" + fence + "json\n" + singleTestBlockTitled(s) + "\n" + fence
		}, false, "bad_fence", true},
		{"object then text", "ROW-OBJECT-THEN-TEXT", "ROW-OBJECT-THEN-TEXT-TAIL", func(s string) string {
			return singleTestTail(singleTestValidBlock + "\ntrailing prose " + s)
		}, false, "invalid_json", true},
		{"array of objects", "ROW-JSON-ARRAY", "ROW-JSON-ARRAY-TAIL", func(s string) string {
			return singleTestTail("[" + singleTestBlockTitled(s) + "]")
		}, false, "invalid_json", true},
		{"wrong laneId", "ROW-WRONG-LANE", "ROW-WRONG-LANE-TAIL", func(s string) string {
			return singleTestTail(`{"laneId":"multi","findings":[{"title":"` + s + `","severity":"high","rationale":"why"}]}`)
		}, false, "parse_failed", true},
	}
	if len(cases) != 10 {
		t.Fatalf("case count = %d, want the 10 S-03 rows", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			review := singleTestReview(tc.marker)
			reply := review + tc.tail(tc.second)
			r, gl, provider, logs := singleTestFixture(t, configurableValidator{}, 1, reply)

			content, _, status, err := r.generateReviewForExplicitModeWithStatus(ctx, EvalModeSingle, "diff --git a/a.go b/a.go", nil, mr)
			if err != nil {
				t.Fatalf("generate single review: %v", err)
			}
			if err := r.postReviewWithFooter(ctx, content, ""); err != nil {
				t.Fatalf("post review: %v", err)
			}

			reviewText := review
			if tc.fullText {
				reviewText = reply
			}
			note := gl.lastNote(t)
			if !strings.Contains(note, tc.marker) {
				t.Errorf("posted note lost marker %q", tc.marker)
			}
			wantNote := ReviewNoteMarker + "\n" + r.validator.SanitizeInput(r.cleanResponse(reviewText))
			if note != wantNote {
				t.Errorf("posted note = %q, want %q", note, wantNote)
			}
			if !tc.fullText {
				if strings.Contains(note, findingsSeparator) {
					t.Errorf("posted note contains %q: %q", findingsSeparator, note)
				}
				if tc.second != "" && strings.Contains(note, tc.second) {
					t.Errorf("posted note contains second marker %q: %q", tc.second, note)
				}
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
			if got, ok := warns[0]["tail_dropped"].(bool); !ok || got != tc.tailDropped {
				t.Errorf("warn tail_dropped = %v (present as bool: %v), want %v", warns[0]["tail_dropped"], ok, tc.tailDropped)
			}
			for _, m := range []string{tc.marker, tc.second} {
				if m != "" && strings.Contains(allLogs, m) {
					t.Errorf("log records contain marker %q", m)
				}
			}
			if provider.calls != 1 {
				t.Errorf("Generate calls = %d, want 1", provider.calls)
			}
		})
	}
}

// TestStructuredFindings_SplitSingleReplyEdgeCases exercises splitSingleReply directly.
func TestStructuredFindings_SplitSingleReplyEdgeCases(t *testing.T) {
	review := singleTestReview("EDGE-REVIEW")
	t.Run("CRLF line endings", func(t *testing.T) {
		reply := review + singleTestTail(singleTestValidBlock)
		reply = strings.ReplaceAll(reply, "\n", "\r\n")
		text, res, reason := splitSingleReply(reply)
		if !res.Available || reason != "" {
			t.Fatalf("available=%v reason=%q, want true/empty", res.Available, reason)
		}
		if strings.Contains(text, findingsSeparator) {
			t.Errorf("review text contains separator: %q", text)
		}
		if !strings.Contains(text, "EDGE-REVIEW") {
			t.Errorf("review text lost the review: %q", text)
		}
	})
	t.Run("oversized fenced payload", func(t *testing.T) {
		big := strings.Repeat("x", lane.DefaultMaxResponseBytes+1)
		payload := `{"laneId":"single","findings":[{"title":"t","severity":"high","rationale":"` + big + `"}]}`
		_, res, reason := splitSingleReply(review + singleTestTail(payload))
		if res.Available || reason != "parse_failed" {
			t.Errorf("available=%v reason=%q, want false/parse_failed", res.Available, reason)
		}
	})
	t.Run("missing laneId", func(t *testing.T) {
		payload := `{"findings":[{"title":"t","severity":"high","rationale":"why"}]}`
		_, res, reason := splitSingleReply(review + singleTestTail(payload))
		if res.Available || reason != "parse_failed" {
			t.Errorf("available=%v reason=%q, want false/parse_failed", res.Available, reason)
		}
	})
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

// allModesProvider answers lane prompts by lane ID (laneErrors first, then
// laneReplies) and everything else as a single-shaped review with one finding.
type allModesProvider struct {
	mu          sync.Mutex
	prompts     []string
	laneReplies map[string]string
	laneErrors  map[string]error
	laneCalls   int
}

func (p *allModesProvider) Generate(_ context.Context, prompt string, _ ai.GenerateOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prompts = append(p.prompts, prompt)
	if strings.Contains(prompt, laneTemplatePrefix) {
		p.laneCalls++
		for id, err := range p.laneErrors {
			if strings.Contains(prompt, laneTemplatePrefix+id) {
				return "", err
			}
		}
		for id, reply := range p.laneReplies {
			if strings.Contains(prompt, laneTemplatePrefix+id) {
				return reply, nil
			}
		}
		return "", errors.New("allModesProvider: unscripted lane prompt")
	}
	if strings.HasPrefix(prompt, "reflection") {
		return "REVIEW VALIDATED", nil
	}
	block := `{"laneId":"single","findings":[{"title":"single-finding","severity":"high","rationale":"why"}]}`
	return singleTestReview("S06-SINGLE-TEXT") + singleTestTail(block), nil
}

func (*allModesProvider) Name() string { return "all-modes-fake" }

func (p *allModesProvider) counts() (total, lanes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.prompts), p.laneCalls
}

// allModesLaneReply is one lane response carrying one finding per title; each
// call site passes distinct file/category so the merge keeps them apart.
func allModesLaneReply(laneID, title, file, category string) string {
	return `{"laneId":"` + laneID + `","findings":[{"title":"` + title + `","severity":"low","rationale":"why",` +
		`"file":"` + file + `","category":"` + category + `"}]}`
}

// TestStructuredFindings_AllModesReturnFindings verifies REQ-04 / S-06.
func TestStructuredFindings_AllModesReturnFindings(t *testing.T) {
	ctx := context.Background()
	input := EvalInput{Diff: "diff --git a/a.go b/a.go", Title: "Structured findings"}
	twoLanes := []laneFixture{
		{id: "spec-conformance", enabled: true},
		{id: "code-diff", enabled: true},
	}
	specReply := allModesLaneReply("spec-conformance", "spec-finding", "a.go", "spec")
	codeReply := allModesLaneReply("code-diff", "code-finding", "b.go", "style")

	newMulti := func(t *testing.T, root string, provider *allModesProvider) *MRInspectReviewer {
		t.Helper()
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider
		r.SetMultiLaneReviewPath(MultiLaneReviewPath{RepoRoot: root, ModelLimits: reviewerModelLimits()})
		return r
	}
	titles := func(res FindingsResult) []string {
		out := make([]string, 0, len(res.Findings))
		for _, f := range res.Findings {
			out = append(out, f.Title)
		}
		return out
	}

	t.Run("single", func(t *testing.T) {
		provider := &allModesProvider{}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider

		outcome, err := r.RunForEval(ctx, EvalModeSingle, input)
		if err != nil {
			t.Fatalf("RunForEval single: %v", err)
		}
		if total, _ := provider.counts(); total != 1 {
			t.Errorf("Generate calls = %d, want 1", total)
		}
		if !strings.Contains(outcome.ReviewText, "S06-SINGLE-TEXT") {
			t.Errorf("ReviewText lost the single review text: %q", outcome.ReviewText)
		}
		if !outcome.Findings.Available || outcome.Findings.Partial {
			t.Errorf("findings available=%t partial=%t, want true/false", outcome.Findings.Available, outcome.Findings.Partial)
		}
		if got := titles(outcome.Findings); len(got) != 1 || got[0] != "single-finding" {
			t.Errorf("finding titles = %v, want [single-finding]", got)
		}
	})

	t.Run("reflect", func(t *testing.T) {
		provider := &allModesProvider{}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.ai = provider

		outcome, err := r.RunForEval(ctx, EvalModeReflect, input)
		if err != nil {
			t.Fatalf("RunForEval reflect: %v", err)
		}
		if total, _ := provider.counts(); total != 2 {
			t.Errorf("Generate calls = %d, want 2 including reflection", total)
		}
		if !outcome.Findings.Available || outcome.Findings.Partial {
			t.Errorf("findings available=%t partial=%t, want true/false", outcome.Findings.Available, outcome.Findings.Partial)
		}
		if got := titles(outcome.Findings); len(got) != 1 || got[0] != "single-finding" {
			t.Errorf("finding titles = %v, want [single-finding]", got)
		}
	})

	t.Run("multi two findings in table order", func(t *testing.T) {
		provider := &allModesProvider{laneReplies: map[string]string{"spec-conformance": specReply, "code-diff": codeReply}}
		r := newMulti(t, writeLaneFixture(t, twoLanes), provider)

		outcome, err := r.RunForEval(ctx, EvalModeMulti, input)
		if err != nil {
			t.Fatalf("RunForEval multi: %v", err)
		}
		if _, lanes := provider.counts(); lanes != 2 {
			t.Errorf("lane Generate calls = %d, want 2", lanes)
		}
		if !outcome.Findings.Available || outcome.Findings.Partial {
			t.Errorf("findings available=%t partial=%t, want true/false", outcome.Findings.Available, outcome.Findings.Partial)
		}
		got := titles(outcome.Findings)
		if len(got) != 2 {
			t.Fatalf("finding titles = %v, want 2 findings", got)
		}
		rowOf := func(title string) int { return strings.Index(outcome.ReviewText, "| "+title+" |") }
		first, second := rowOf(got[0]), rowOf(got[1])
		if first < 0 || second < 0 {
			t.Fatalf("ReviewText table lacks a row for %v: %q", got, outcome.ReviewText)
		}
		if first >= second {
			t.Errorf("findings order %v does not match table row order (rows at %d, %d)", got, first, second)
		}
	})

	t.Run("multi zero findings from both lanes", func(t *testing.T) {
		provider := &allModesProvider{laneReplies: map[string]string{
			"spec-conformance": `{"laneId":"spec-conformance","findings":[]}`,
			"code-diff":        `{"laneId":"code-diff","findings":[]}`,
		}}
		r := newMulti(t, writeLaneFixture(t, twoLanes), provider)

		outcome, err := r.RunForEval(ctx, EvalModeMulti, input)
		if err != nil {
			t.Fatalf("RunForEval multi: %v", err)
		}
		if _, lanes := provider.counts(); lanes != 2 {
			t.Errorf("lane Generate calls = %d, want 2", lanes)
		}
		if !outcome.Findings.Available {
			t.Errorf("findings available = false, want true")
		}
		if outcome.Findings.Findings == nil {
			t.Errorf("findings list is nil, want a non-nil empty slice")
		}
		if len(outcome.Findings.Findings) != 0 {
			t.Errorf("findings = %+v, want none", outcome.Findings.Findings)
		}
	})

	t.Run("multi one lane fails", func(t *testing.T) {
		provider := &allModesProvider{
			laneReplies: map[string]string{"spec-conformance": specReply},
			laneErrors:  map[string]error{"code-diff": errors.New("code diff provider unavailable")},
		}
		r := newMulti(t, writeLaneFixture(t, twoLanes), provider)

		outcome, err := r.RunForEval(ctx, EvalModeMulti, input)
		if err != nil {
			t.Fatalf("RunForEval multi: %v", err)
		}
		if _, lanes := provider.counts(); lanes != 2 {
			t.Errorf("lane Generate calls = %d, want 2", lanes)
		}
		if !strings.Contains(outcome.ReviewText, "Failed lane code-diff") || !strings.Contains(outcome.ReviewText, "lane response generation failed after") {
			t.Errorf("ReviewText does not name the failed lane: %q", outcome.ReviewText)
		}
		if strings.Contains(outcome.ReviewText, "code diff provider unavailable") {
			t.Errorf("ReviewText carries the provider error: %q", outcome.ReviewText)
		}
		if !outcome.Findings.Available || !outcome.Findings.Partial {
			t.Errorf("findings available=%t partial=%t, want true/true", outcome.Findings.Available, outcome.Findings.Partial)
		}
		if got := titles(outcome.Findings); len(got) != 1 || got[0] != "spec-finding" {
			t.Errorf("finding titles = %v, want [spec-finding]", got)
		}
	})

	t.Run("multi both lanes fail", func(t *testing.T) {
		provider := &allModesProvider{laneErrors: map[string]error{
			"spec-conformance": errors.New("spec provider unavailable"),
			"code-diff":        errors.New("code diff provider unavailable"),
		}}
		r := newMulti(t, writeLaneFixture(t, twoLanes), provider)

		outcome, err := r.RunForEval(ctx, EvalModeMulti, input)
		if err == nil {
			t.Errorf("RunForEval error = nil, want the all-lanes-failed error")
		}
		if _, lanes := provider.counts(); lanes != 2 {
			t.Errorf("lane Generate calls = %d, want 2", lanes)
		}
		if outcome.Findings.Available {
			t.Errorf("findings available = true, want false")
		}
	})

	t.Run("multi normative eviction under fail policy", func(t *testing.T) {
		root := writeLaneFixture(t, []laneFixture{
			{id: "spec-conformance", enabled: true},
			{id: "normative-standards", enabled: true},
			{id: "code-diff", enabled: true},
		})
		lanesPath := filepath.Join(root, "projects", "lanes.yaml")
		lanesYAML, err := os.ReadFile(lanesPath)
		if err != nil {
			t.Fatalf("read lanes fixture: %v", err)
		}
		lanesYAML = []byte(strings.Replace(string(lanesYAML),
			"id: normative-standards\n    enabled: true\n",
			"id: normative-standards\n    enabled: true\n    model: normative-tiny\n", 1))
		lanesYAML = []byte(strings.Replace(string(lanesYAML),
			"intent: review normative-standards\n    resources:\n      sets: []\n",
			"intent: review normative-standards\n    resources:\n      sets: [binding-standards]\n", 1))
		if err := os.WriteFile(lanesPath, lanesYAML, 0o644); err != nil {
			t.Fatalf("write lanes fixture: %v", err)
		}
		resourcesYAML := []byte("sets:\n  - name: binding-standards\n    mode: full\n    paths: []\n")
		if err := os.WriteFile(filepath.Join(root, "projects", "resources.yaml"), resourcesYAML, 0o644); err != nil {
			t.Fatalf("write resources fixture: %v", err)
		}
		resourceRegistry, err := resources.Load(root, "")
		if err != nil {
			t.Fatalf("load resources fixture: %v", err)
		}

		t.Setenv("MRI_PROMPT_BUDGET_FACTOR", "1")
		provider := &allModesProvider{laneReplies: map[string]string{
			"spec-conformance":    specReply,
			"normative-standards": allModesLaneReply("normative-standards", "normative-finding", "c.go", "normative"),
			"code-diff":           codeReply,
		}}
		r, _ := newReviewerFixture(t, fakeComposer{prompt: "single prompt"})
		r.cfg.RAGOnNormativeEviction = "fail"
		r.ai = provider
		fullLoader := &testfake.FakeFullLoader{DefaultResponse: testfake.FullLoaderResponse{
			Result: rag.FullResult{Docs: []rag.FullDoc{{
				Source:      "binding-standards",
				ResourceSet: "binding-standards",
				Bytes:       []byte(strings.Repeat("OVERSIZED-BINDING-STANDARD-", 4_000)),
			}}},
		}}
		r.SetMultiLaneReviewPath(MultiLaneReviewPath{
			RepoRoot:         root,
			ResourceRegistry: resourceRegistry,
			FullLoader:       fullLoader,
			ModelLimits:      map[string]int{"gemini-test": 1_000_000, "normative-tiny": 4_000},
		})

		outcome, _ := r.RunForEval(ctx, EvalModeMulti, input)
		// Guard: the eviction path really ran, so the absence below is not vacuous.
		if !strings.Contains(outcome.ReviewText, "normative section evicted") {
			t.Fatalf("ReviewText does not show the normative eviction failure: %q", outcome.ReviewText)
		}
		if outcome.Findings.Available {
			t.Errorf("findings available = true, want false when required content was evicted")
		}
	})

	t.Run("multi degrades to single on unloadable lanes config", func(t *testing.T) {
		root := writeLaneFixture(t, twoLanes)
		if err := os.WriteFile(filepath.Join(root, "projects", "lanes.yaml"), []byte("lanes: [\n"), 0o644); err != nil {
			t.Fatalf("write broken lanes.yaml: %v", err)
		}
		provider := &allModesProvider{}
		r := newMulti(t, root, provider)

		outcome, err := r.RunForEval(ctx, EvalModeMulti, input)
		if err != nil {
			t.Fatalf("RunForEval multi: %v", err)
		}
		// Guard: the degradation path ran and only the single review was called.
		if total, lanes := provider.counts(); total != 1 || lanes != 0 {
			t.Errorf("Generate calls total=%d lane=%d, want 1/0", total, lanes)
		}
		if !outcome.Degraded || !strings.Contains(outcome.ReviewText, "S06-SINGLE-TEXT") {
			t.Fatalf("outcome did not degrade to the single review: degraded=%t text=%q", outcome.Degraded, outcome.ReviewText)
		}
		if !outcome.Findings.Available || outcome.Findings.Partial {
			t.Errorf("findings available=%t partial=%t, want true/false", outcome.Findings.Available, outcome.Findings.Partial)
		}
		if got := titles(outcome.Findings); len(got) != 1 || got[0] != "single-finding" {
			t.Errorf("finding titles = %v, want the single reply's [single-finding]", got)
		}
	})
}
