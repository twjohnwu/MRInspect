package evalrun

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/logger"
	"mrinspect/internal/reviewer"
	"mrinspect/internal/testfake"
)

// This file is a white-box (package evalrun) test for the same reason as
// modes_test.go: it drives the real runLoaded wiring through the unexported
// withProviderFactory seam.

// findingsReportSection returns the text of the `heading` section of report:
// everything after the heading line up to the nearest following line that
// equals one of the stop headings (or the end of report). Stop headings are
// passed explicitly because review text itself contains "## ..." lines, so
// heading levels alone cannot delimit a section. ok is false when the heading
// is absent.
func findingsReportSection(report, heading string, stops ...string) (section string, ok bool) {
	start := strings.Index(report, "\n"+heading+"\n")
	if start < 0 {
		return "", false
	}
	body := report[start+1+len(heading)+1:]
	end := len(body)
	for _, stop := range stops {
		if stop == "" {
			continue
		}
		if i := strings.Index(body, "\n"+stop+"\n"); i >= 0 && i < end {
			end = i
		}
	}
	return body[:end], true
}

// findingsLines returns the lines of section that start with "Findings:".
func findingsLines(section string) []string {
	var lines []string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "Findings:") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestEvalReport_ListsFindingsSummary verifies REQ-04 / S-07: every
// successful mode-run section of the eval report carries one
// `Findings: available=<bool> partial=<bool> count=<n>` line, and failed
// mode-run sections carry none.
func TestEvalReport_ListsFindingsSummary(t *testing.T) {
	dir := t.TempDir()
	diff := "# mrinspect-fixture: source=abc123 kind=logic\n" +
		"--- a/internal/service.go\n" +
		"+++ b/internal/service.go\n" +
		"@@ -1 +1 @@\n" +
		"-return oldValue\n" +
		"+return newValue\n"
	for _, name := range []string{"01-first.diff", "02-second.diff"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(diff), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}
	cfg := enrichmentEvalConfig(t, false)

	const fence = "```"
	review := "## Code Review\n\n## Findings\nS07-REVIEW-TEXT: the changed return value was reviewed against its callers " +
		"and two material problems were located in the reviewed diff.\n\n## Verdict\napproved"
	twoFindings := review + "\nMRINSPECT-FINDINGS-JSON\n" + fence + "json\n" +
		`{"laneId":"single","findings":[` +
		`{"title":"first finding","severity":"high","rationale":"why one","file":"a.go","line":10},` +
		`{"title":"second finding","severity":"high","rationale":"why two","file":"b.go","line":20}]}` +
		"\n" + fence
	providerErr := errors.New("S07 provider unavailable")

	// Runs are sequential (fixture by fixture, mode by mode), so a queue
	// scripts them in order: 01 single (1 call), 01 reflect (review plus
	// reflection reply, neither with a separator line). Every later call,
	// i.e. all of 02's single and reflect attempts, gets the provider error.
	fake := &testfake.FakeProvider{
		Responses: []testfake.ProviderResponse{
			{Output: twoFindings},
			{Output: review},
			{Output: "REVIEW VALIDATED"},
		},
		DefaultResponse: testfake.ProviderResponse{Err: providerErr},
	}
	reportPath := filepath.Join(t.TempDir(), "REPORT.md")
	log := logger.NewWithWriter(slog.LevelError, "", io.Discard)

	err := RunWithConfig(context.Background(), dir, reportPath, cfg, log,
		withProviderFactory(func(config.Config, *logger.Logger) (ai.Provider, error) {
			return fake, nil
		}),
		WithModes(reviewer.EvalModeSingle, reviewer.EvalModeReflect))
	if err != nil {
		t.Fatalf("RunWithConfig: %v", err)
	}

	// 3 scripted replies plus at least one failing call each for 02's single
	// and reflect runs. Fewer means the script was not consumed as intended.
	if got := fake.GenerateCallCount(); got < 5 {
		t.Errorf("provider Generate call count = %d, want at least 5", got)
	}

	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	report := string(data)

	type sectionWant struct {
		fixtureHeading string
		nextFixture    string // heading that ends the fixture section; "" for the last
		modeHeading    string
		nextMode       string // heading that ends the mode section; "" for the last
		failed         bool
		wantLine       string // "" means no Findings: line at all
	}
	wants := []sectionWant{
		{"## 01-first.diff", "## 02-second.diff", "### single", "### reflect", false, "Findings: available=true partial=false count=2"},
		{"## 01-first.diff", "## 02-second.diff", "### reflect", "", false, "Findings: available=false partial=false count=0"},
		{"## 02-second.diff", "", "### single", "### reflect", true, ""},
		{"## 02-second.diff", "", "### reflect", "", true, ""},
	}
	for _, w := range wants {
		name := w.fixtureHeading + " " + w.modeHeading
		fixtureSection, ok := findingsReportSection(report, w.fixtureHeading, w.nextFixture)
		if !ok {
			t.Errorf("report has no %q section:\n%s", w.fixtureHeading, report)
			continue
		}
		section, ok := findingsReportSection(fixtureSection, w.modeHeading, w.nextMode)
		if !ok {
			t.Errorf("%s: section missing from report:\n%s", name, fixtureSection)
			continue
		}
		if failed := strings.Contains(section, "Mode failed:"); failed != w.failed {
			t.Errorf("%s: contains \"Mode failed:\" = %t, want %t:\n%s", name, failed, w.failed, section)
		}
		if !w.failed && !strings.Contains(section, "S07-REVIEW-TEXT") {
			t.Errorf("%s: successful section lacks the review text:\n%s", name, section)
		}
		got := findingsLines(section)
		if w.wantLine == "" {
			if len(got) != 0 {
				t.Errorf("%s: failed section has Findings: lines %q, want none", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0] != w.wantLine {
			t.Errorf("%s: Findings: lines = %q, want exactly [%q]\nsection:\n%s", name, got, w.wantLine, section)
		}
	}
}
