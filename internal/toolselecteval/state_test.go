package toolselecteval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mrinspect/internal/logger"
	"mrinspect/internal/mcpserver"
)

func stateTestTools() []mcpserver.ToolDefinition {
	return []mcpserver.ToolDefinition{
		{Name: "list_findings", Description: "Lists findings.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "review_history", Description: "Shows history.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "review_mr", Description: "Reviews an MR.", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
}

func stateTestHeader(tools []mcpserver.ToolDefinition, qs []Question, runs int) Header {
	names := make([]string, len(tools))
	for i, tl := range tools {
		names[i] = tl.Name
	}
	return Header{
		GeneratedAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Provider:        "fake",
		Model:           "fake-model",
		RunsPerQuestion: runs,
		ToolsHash:       ToolsHash(tools),
		ToolNames:       names,
		Questions:       len(qs),
	}
}

// scriptOf returns n copies of one scripted response.
func scriptOf(n int, r scriptedResponse) []scriptedResponse {
	out := make([]scriptedResponse, n)
	for i := range out {
		out[i] = r
	}
	return out
}

// REQ-04 / S-07: a second run reuses completed runs and sends only the rest;
// three consecutive incomplete sent requests stop the run.
func TestState_ResumeAndStopRule(t *testing.T) {
	tools := stateTestTools()
	qs := []Question{
		{ID: "q1", Lang: "en", Prompt: "Review merge request 1", Tool: "review_mr"},
		{ID: "q2", Lang: "en", Prompt: "Review merge request 2", Tool: "review_mr"},
		{ID: "q3", Lang: "en", Prompt: "Review merge request 3", Tool: "review_mr"},
	}
	opts := Options{Interval: 0}
	ok := scriptedResponse{result: toolCall("review_mr", `{"mr_iid":1}`)}
	failing := scriptedResponse{err: errors.New("quota exceeded")}

	// First run: the provider answers the first 3 requests, then errors.
	prov1 := &fakeProvider{script: append(scriptOf(3, ok), scriptOf(6, failing)...)}
	deps, statePath := newRunDeps(t, prov1, tools, qs, 3)
	res, err := Run(context.Background(), opts, deps)
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if got := len(prov1.requests); got != 6 {
		t.Errorf("first run: provider called %d times, want 6", got)
	}
	if got := len(stateLines(t, statePath)); got != 3 {
		t.Errorf("first run: state file has %d lines, want 3", got)
	}
	if got := len(res.Slots) - res.Incomplete(); got != 3 {
		t.Errorf("first run: %d completed, want 3", got)
	}
	if got := res.Incomplete(); got != 6 {
		t.Errorf("first run: %d incomplete, want 6", got)
	}
	if res.Incomplete() == 0 {
		t.Errorf("first run: Incomplete() is 0, want non-zero (non-zero exit code)")
	}

	// Second run: same state file, a provider that always answers.
	prov2 := &fakeProvider{script: scriptOf(9, ok)}
	deps2, _ := newRunDeps(t, prov2, tools, qs, 3)
	deps2.StatePath = statePath
	res2, err := Run(context.Background(), opts, deps2)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got := len(prov2.requests); got != 6 {
		t.Errorf("second run: provider called %d times, want 6", got)
	}
	if got := len(stateLines(t, statePath)); got != 9 {
		t.Errorf("second run: state file has %d lines, want 9", got)
	}
	if got := res2.Incomplete(); got != 0 {
		t.Errorf("second run: %d incomplete, want 0 (exit code 0)", got)
	}
}

// REQ-04 / S-08: only what the model receives (prompt, tool definitions,
// model name, degraded variant) invalidates stored results; a question's id,
// tool and args do not, and the report follows the new labels.
func TestState_WhatInvalidatesResults(t *testing.T) {
	tools := stateTestTools()
	baseQ := Question{ID: "q1", Lang: "en", Prompt: "Review merge request 1", Tool: "review_mr",
		Args: map[string]any{"mr_iid": float64(1)}}
	ok := scriptedResponse{result: toolCall("review_mr", `{"mr_iid":1}`)}

	// Baseline: one question, three completed runs.
	prov0 := &fakeProvider{script: scriptOf(3, ok)}
	deps0, basePath := newRunDeps(t, prov0, tools, []Question{baseQ}, 3)
	if _, err := Run(context.Background(), Options{}, deps0); err != nil {
		t.Fatalf("baseline Run: %v", err)
	}
	baseline, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("read baseline state: %v", err)
	}
	if got := len(stateLines(t, basePath)); got != 3 {
		t.Fatalf("baseline state has %d lines, want 3", got)
	}

	cases := []struct {
		name      string
		change    func(d *Deps, o *Options)
		wantCalls int
		checkText func(t *testing.T, report string)
	}{
		{"prompt word changed", func(d *Deps, _ *Options) {
			d.Questions = []Question{withQuestion(baseQ, func(q *Question) { q.Prompt = "Review merge request 2" })}
		}, 3, nil},
		{"tool description changed", func(d *Deps, _ *Options) {
			d.Tools = append([]mcpserver.ToolDefinition(nil), tools...)
			d.Tools[2].Description = "Reviews an MR!"
		}, 3, nil},
		{"model changed", func(d *Deps, _ *Options) { d.Model = "other-model" }, 3, nil},
		{"degrade review_mr", func(_ *Deps, o *Options) { o.Degrade = "review_mr" }, 3, nil},
		{"degrade list_findings", func(_ *Deps, o *Options) { o.Degrade = "list_findings" }, 0, nil},
		{"question id changed", func(d *Deps, _ *Options) {
			d.Questions = []Question{withQuestion(baseQ, func(q *Question) { q.ID = "q1-renamed" })}
		}, 0, func(t *testing.T, report string) {
			if !strings.Contains(report, "| q1-renamed |") || strings.Contains(report, "| q1 |") {
				t.Errorf("report does not show the new question id:\n%s", report)
			}
		}},
		{"question tool changed", func(d *Deps, _ *Options) {
			d.Questions = []Question{withQuestion(baseQ, func(q *Question) { q.Tool = "list_findings" })}
		}, 0, func(t *testing.T, report string) {
			wantReportLine(t, report, "嚴格命中率：0/3（0%）")
			wantReportLine(t, report, "工具命中率：0/3（0%）")
		}},
		{"question args changed", func(d *Deps, _ *Options) {
			d.Questions = []Question{withQuestion(baseQ, func(q *Question) {
				q.Args = map[string]any{"mr_iid": float64(2)}
			})}
		}, 0, func(t *testing.T, report string) {
			wantReportLine(t, report, "嚴格命中率：0/3（0%）")
			wantReportLine(t, report, "工具命中率：3/3（100%）")
		}},
		{"nothing changed", func(*Deps, *Options) {}, 0, func(t *testing.T, report string) {
			wantReportLine(t, report, "嚴格命中率：3/3（100%）")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := &fakeProvider{script: scriptOf(9, ok)}
			deps, _ := newRunDeps(t, prov, tools, []Question{baseQ}, 3)
			deps.StatePath = filepath.Join(t.TempDir(), "state.jsonl")
			if err := os.WriteFile(deps.StatePath, baseline, 0o644); err != nil {
				t.Fatalf("copy baseline: %v", err)
			}
			opts := Options{}
			tc.change(&deps, &opts)

			res, err := Run(context.Background(), opts, deps)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := len(prov.requests); got != tc.wantCalls {
				t.Errorf("provider called %d times, want %d", got, tc.wantCalls)
			}
			if opts.Degrade != "" {
				// Only the degraded round is sent.
				for i, req := range prov.requests {
					for _, spec := range req.Tools {
						if spec.Name == "review_mr" && spec.Description != degradedDescription {
							t.Errorf("request %d is not from the degraded round", i)
						}
					}
				}
			}
			if tc.checkText != nil {
				report, _ := BuildReport(stateTestHeader(deps.Tools, deps.Questions, 3), res, opts)
				tc.checkText(t, report)
			}
		})
	}
}

func withQuestion(q Question, edit func(*Question)) Question {
	edit(&q)
	return q
}

func wantReportLine(t *testing.T, report, want string) {
	t.Helper()
	if !strings.Contains(report, want) {
		t.Errorf("report lacks %q:\n%s", want, report)
	}
}

// REQ-04 / S-09: unreadable state lines are skipped with one Warn each,
// argument text is kept raw, a file without a final newline gets one before
// the next append, the last line wins for a repeated key, and no credential
// reaches the state file, the log or the report.
func TestState_CorruptLinesRawArgsAndNoKey(t *testing.T) {
	const fakeKey = "zq81-fake-credential-77"
	tools := stateTestTools()
	q := Question{ID: "q1", Lang: "en", Prompt: "Review merge request 1", Tool: "review_mr",
		Args: map[string]any{"mr_iid": float64(1)}}
	qs := []Question{q}
	opts := Options{}

	valid := Record{
		Provider: "fake", Model: "fake-model", RequestHash: requestHash(q.Prompt, tools),
		Run: 1, Variant: normalVariant, QuestionID: "q1", Tool: "review_mr",
		ArgsText: `{"mr_iid":1}`, CallCount: 1, At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	validLine, err := json.Marshal(valid)
	if err != nil {
		t.Fatalf("encode seed record: %v", err)
	}
	truncated := `{"provider":"fake","model":"fa` // cut mid-line, no newline
	seed := string(validLine) + "\nthis is not json\n" + truncated

	var logBuf bytes.Buffer
	log := logger.NewRedactingWithWriter(slog.LevelDebug, "", &logBuf, []string{fakeKey}).Slog()

	// First run: run 1 is reused, run 2 gets raw bad args, run 3 errors with the key.
	prov1 := &fakeProvider{script: []scriptedResponse{
		{result: toolCall("review_mr", `{not json`)},
		{err: errors.New("upstream rejected key " + fakeKey)},
	}}
	deps, statePath := newRunDeps(t, prov1, tools, qs, 3)
	deps.Log = log
	if err := os.WriteFile(statePath, []byte(seed), 0o644); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	res, err := Run(context.Background(), opts, deps)
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if got := len(prov1.requests); got != 2 {
		t.Errorf("first run: provider called %d times, want 2 (run 1 reused)", got)
	}
	if res.Slots[0].Record == nil {
		t.Errorf("first run: run 1 was not reused from the valid line")
	}
	if res.Slots[1].Record == nil || res.Slots[1].Record.ArgsText != `{not json` {
		t.Errorf("first run: run 2 record = %+v, want completed with raw args text", res.Slots[1].Record)
	}
	warns, failedWarns := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if strings.Contains(line, `"level":"WARN"`) {
			warns++
			if strings.Contains(line, "request failed") {
				failedWarns++
			}
		}
	}
	if got := warns - failedWarns; got != 2 {
		t.Errorf("first run: %d Warn lines for unreadable state lines, want 2 (log: %s)", got, logBuf.String())
	}

	lines := stateLines(t, statePath)
	if len(lines) != 4 {
		t.Fatalf("state file has %d lines, want 4 (valid, junk, truncated, new)", len(lines))
	}
	if lines[2] != truncated {
		t.Errorf("truncated line was altered: %q", lines[2])
	}
	var added Record
	if err := json.Unmarshal([]byte(lines[3]), &added); err != nil {
		t.Errorf("new record is not alone on its line: %v (line %q)", err, lines[3])
	} else if added.ArgsText != `{not json` || added.Run != 2 {
		t.Errorf("new record = %+v, want run 2 with raw args text", added)
	}

	// Second run: run 2's stored line is reused; only run 3 is sent again.
	prov2 := &fakeProvider{script: []scriptedResponse{{err: errors.New("upstream rejected key " + fakeKey)}}}
	deps2, _ := newRunDeps(t, prov2, tools, qs, 3)
	deps2.StatePath = statePath
	deps2.Log = log
	res2, err := Run(context.Background(), opts, deps2)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got := len(prov2.requests); got != 1 {
		t.Errorf("second run: provider called %d times, want 1 (runs 1 and 2 reused)", got)
	}
	if res2.Slots[1].Record == nil || res2.Slots[1].Record.ArgsText != `{not json` {
		t.Errorf("second run: run 2 not reused with its raw args text")
	}

	// The key appears nowhere.
	stateData, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	report, _ := BuildReport(stateTestHeader(tools, qs, 3), res2, opts)
	for name, text := range map[string]string{"state file": string(stateData), "log": logBuf.String(), "report": report} {
		if strings.Contains(text, fakeKey) {
			t.Errorf("%s contains the credential", name)
		}
	}

	// Last line wins for a repeated key.
	later := valid
	later.Tool = "list_findings"
	laterLine, err := json.Marshal(later)
	if err != nil {
		t.Fatalf("encode later record: %v", err)
	}
	prov3 := &fakeProvider{}
	deps3, dupPath := newRunDeps(t, prov3, tools, qs, 1)
	if err := os.WriteFile(dupPath, []byte(string(validLine)+"\n"+string(laterLine)+"\n"), 0o644); err != nil {
		t.Fatalf("seed duplicate state: %v", err)
	}
	res3, err := Run(context.Background(), opts, deps3)
	if err != nil {
		t.Fatalf("duplicate-key Run: %v", err)
	}
	if got := len(prov3.requests); got != 0 {
		t.Errorf("duplicate key: provider called %d times, want 0", got)
	}
	if res3.Slots[0].Record == nil || res3.Slots[0].Record.Tool != "list_findings" {
		t.Errorf("duplicate key: record = %+v, want the later line (list_findings)", res3.Slots[0].Record)
	}
}
