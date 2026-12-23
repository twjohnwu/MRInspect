package qualityeval

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The REQ-06 sections after the header, by index into reportGroup.
const (
	sectionStatus = iota
	sectionRates
	sectionUnmatched
	sectionTable
	sectionSignal
	sectionCount
)

// reportSections are the words the heading of each section holds, in order.
var reportSections = [sectionCount]string{"完成狀況", "recall 與警報率", "未對上的 finding", "逐題表", "訊號"}

// reportGroup is sections 2 to 6 of one mode.
type reportGroup struct {
	modeHeading string // the last other heading above the group
	sections    [sectionCount][]string
}

// parseReport splits a report into the header lines and one group per mode. It
// fails unless every group has every section once, in the order of REQ-06.
func parseReport(t *testing.T, markdown string, wantGroups int) (header []string, groups []reportGroup) {
	t.Helper()
	section, next, other := -1, 0, ""
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(line, "#") {
			section = slices.IndexFunc(reportSections[:], func(name string) bool { return strings.Contains(line, name) })
			if section < 0 {
				other = line
				continue
			}
			if section != next {
				t.Fatalf("section %q out of order, want %q:\n%s", line, reportSections[next], markdown)
			}
			if section == sectionStatus {
				groups = append(groups, reportGroup{modeHeading: other})
			}
			next = (next + 1) % sectionCount
			continue
		}
		switch {
		case section >= 0:
			lines := &groups[len(groups)-1].sections[section]
			*lines = append(*lines, line)
		case len(groups) == 0:
			header = append(header, line)
		}
	}
	if len(groups) != wantGroups || next != sectionStatus {
		t.Fatalf("report has %d section groups (last one complete: %t), want %d:\n%s",
			len(groups), next == sectionStatus, wantGroups, markdown)
	}
	return header, groups
}

// reportValue is what follows label on the one list item or table row that
// starts with it.
func reportValue(t *testing.T, lines []string, label string) string {
	t.Helper()
	rule := regexp.MustCompile(`^[-*|\s]*` + regexp.QuoteMeta(label) + `\s*[：:|]\s*(.*?)[\s|]*$`)
	var found []string
	for _, line := range lines {
		if m := rule.FindStringSubmatch(line); m != nil {
			found = append(found, m[1])
		}
	}
	if len(found) != 1 {
		t.Errorf("%d lines give a value for %q, want 1:\n%s", len(found), label, strings.Join(lines, "\n"))
		return ""
	}
	return found[0]
}

// checkValues checks the value of each label.
func checkValues(t *testing.T, lines []string, want map[string]string) {
	t.Helper()
	for label, value := range want {
		if got := reportValue(t, lines, label); got != value {
			t.Errorf("%s = %q, want %q", label, got, value)
		}
	}
}

var shownRate = regexp.MustCompile(`^(\d+/\d+)（(\d+(?:\.\d+)?)%）$`)

// checkRates checks the five rates. The spec does not say how a percentage is
// rounded, so any rounding to a whole percent or finer passes.
func checkRates(t *testing.T, lines []string, recall, planted, reverted, paired, alarm Rate) {
	t.Helper()
	for _, tc := range []struct {
		label string
		want  Rate
	}{
		{"整體 recall", recall}, {"planted", planted}, {"reverted", reverted},
		{"配對題 recall", paired}, {"警報率", alarm},
	} {
		got := reportValue(t, lines, tc.label)
		if tc.want.Den == 0 {
			if got != "n/a" {
				t.Errorf("%s = %q, want n/a", tc.label, got)
			}
			continue
		}
		counts := fmt.Sprintf("%d/%d", tc.want.Num, tc.want.Den)
		percent := 100 * float64(tc.want.Num) / float64(tc.want.Den)
		m := shownRate.FindStringSubmatch(got)
		if m == nil || m[1] != counts {
			t.Errorf("%s = %q, want %s（percent%%）", tc.label, got, counts)
			continue
		}
		if shown, err := strconv.ParseFloat(m[2], 64); err != nil || math.Abs(shown-percent) > 0.5 {
			t.Errorf("%s = %q, want about %.1f%%", tc.label, got, percent)
		}
	}
}

// checkStatus checks the completion line.
func checkStatus(t *testing.T, lines []string, requested, complete, incomplete, unstructured int) {
	t.Helper()
	i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "要求 ") })
	if i < 0 {
		t.Errorf("no completion line:\n%s", strings.Join(lines, "\n"))
		return
	}
	if got := strings.HasPrefix(lines[i], "INCOMPLETE"); got != (incomplete > 0) {
		t.Errorf("completion line starts with INCOMPLETE = %t, want %t: %q", got, incomplete > 0, lines[i])
	}
	for _, want := range []string{
		fmt.Sprintf("要求 %d 次", requested), fmt.Sprintf("，完成 %d 次", complete),
		fmt.Sprintf("未完成 %d 次", incomplete), fmt.Sprintf("沒有結構化結果 %d 次", unstructured),
	} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("completion line %q lacks %q", lines[i], want)
		}
	}
}

// checkTable checks the rows of the per-case table, each given as its cells
// joined by spaces. The per-run counts may share a cell or have one each.
func checkTable(t *testing.T, lines []string, want ...string) {
	t.Helper()
	var got []string
	width, body := 0, false
	for _, line := range lines {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if n := strings.Count(line, "|"); width == 0 {
			width = n
		} else if n != width {
			t.Errorf("table row %q has %d bars, want %d", line, n, width)
		}
		if strings.HasPrefix(line, "|-") || strings.HasPrefix(line, "| -") && !body {
			body = true
			continue
		}
		if body {
			got = append(got, strings.Join(strings.Fields(strings.NewReplacer("|", " ", ",", " ").Replace(line)), " "))
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("table rows = %q, want %q", got, want)
	}
}

var signalLine = regexp.MustCompile(`(?m)^signal: (\w+)`)

// checkSignal checks the one conclusion of a group; "none" also has to say that
// the measurement cannot tell defective code from correct code.
func checkSignal(t *testing.T, group reportGroup, want string) {
	t.Helper()
	text := strings.Join(group.sections[sectionSignal], "\n")
	found := signalLine.FindAllStringSubmatch(text, -1)
	if len(found) != 1 || found[0][1] != want {
		t.Errorf("signal section has %q, want one line signal: %s", text, want)
	}
	if got := strings.Contains(text, "分不出"); got != (want == "none") {
		t.Errorf("signal section says the measurement cannot tell = %t, want %t: %q", got, want == "none", text)
	}
}

// reportCase is a scoredCase with an id.
func reportCase(id, kind string, files ...string) Case {
	c := scoredCase(kind, files...)
	c.ID = id
	return c
}

// regionCase is a reportCase with n regions.
func regionCase(id, kind string, n int) Case {
	files := make([]string, n)
	for i := range files {
		files[i] = fmt.Sprintf("%s-%d.go", id, i+1)
	}
	return reportCase(id, kind, files...)
}

// controlCase is a control regionCase that points to the case pairsWith.
func controlCase(id, pairsWith string, n int) Case {
	c := regionCase(id, kindControl, n)
	c.PairsWith = pairsWith
	return c
}

// reviewed is a complete slot of c whose findings hit its first n regions,
// followed by extra.
func reviewed(c Case, n int, extra ...Finding) Slot {
	s := Slot{Complete: true, Structured: true, Findings: []Finding{}}
	for _, r := range c.Regions[:n] {
		s.Findings = append(s.Findings, finding(r.File, 15))
	}
	s.Findings = append(s.Findings, extra...)
	return s
}

// notReviewed is a slot that did not complete.
func notReviewed(reason string) Slot { return Slot{Reason: reason} }

// slotsOf numbers the slots as the runs of c in mode.
func slotsOf(mode string, c Case, slots ...Slot) []Slot {
	for i := range slots {
		slots[i].CaseID, slots[i].Mode, slots[i].Run = c.ID, mode, i+1
	}
	return slots
}

// reportInput is a single mode input over the slots of its cases.
func reportInput(runs int, cases []Case, slots ...[]Slot) ReportInput {
	return ReportInput{
		Cases: cases, Modes: []string{modeSingle}, Runs: runs,
		Result: RunResult{Slots: slices.Concat(slots...)},
		Header: []HeaderLine{
			{"provider", "fakeprov"}, {"模型", "fake-model-1"},
			{"服務名稱", "svc-a"}, {"服務類型", "backend"}, {"輸出 token 上限", "8192"},
			{"diff 佔 prompt 的比例", "0.6"}, {"prompt 預算係數", "0.9"}, {"模型上限表", "fake-model-1:2000"},
		},
		Now: stateTestTime,
	}
}

// noLineFinding is a finding without a usable line.
func noLineFinding(file string) Finding { return Finding{File: file, Severity: "high"} }

// scenarioInput holds the nine runs of S-11.
func scenarioInput() ReportInput {
	planted := reportCase("planted-two", kindPlanted, "x.go", "y.go")
	reverted := reportCase("reverted-one", kindReverted, "z.go")
	control := reportCase("control-one", kindControl, "c.go")
	control.PairsWith = planted.ID
	return reportInput(3, []Case{planted, reverted, control},
		slotsOf(modeSingle, planted,
			reviewed(planted, 2, graded("high", "x.go", 30), noLineFinding("x.go")),
			reviewed(planted, 1, graded("high", "x.go", 30)),
			reviewed(planted, 0, graded("low", "x.go", 30))),
		slotsOf(modeSingle, reverted, reviewed(reverted, 1), notReviewed("partial result"), reviewed(reverted, 1)),
		slotsOf(modeSingle, control,
			reviewed(control, 0, graded("medium", "c.go", 30)),
			reviewed(control, 1, graded("medium", "c.go", 30)),
			reviewed(control, 0)),
	)
}

// TestReport_Numbers covers REQ-06 / S-11: the sections in order and every
// number of the scenario on its own line.
func TestReport_Numbers(t *testing.T) {
	in := scenarioInput()
	report := BuildReport(in)

	t.Run("result", func(t *testing.T) {
		if want := []ModeSignal{{modeSingle, "unknown"}}; !slices.Equal(report.Signals, want) {
			t.Errorf("Signals = %v, want %v", report.Signals, want)
		}
		if report.Complete {
			t.Error("Complete = true with an incomplete run")
		}
	})
	t.Run("header", func(t *testing.T) {
		header, _ := parseReport(t, report.Markdown, 1)
		want := map[string]string{"模式": modeSingle, "題數": "3", "每題次數": "3"}
		last := -1
		for _, h := range in.Header {
			want[h.Name] = h.Value
			at := slices.IndexFunc(header, func(line string) bool {
				return strings.Contains(line, h.Name) && strings.Contains(line, h.Value)
			})
			if at <= last {
				t.Errorf("header line %q is at %d, want after line %d", h.Name, at, last)
			}
			last = at
		}
		checkValues(t, header, want)
		text := strings.Join(header, "\n")
		if !strings.Contains(text, "2026-12-22") || !strings.Contains(text, "10:00") {
			t.Errorf("header lacks the time:\n%s", text)
		}
		if !slices.ContainsFunc(header, func(line string) bool {
			return strings.Contains(line, "範本") && strings.Contains(line, "不在識別鍵")
		}) {
			t.Errorf("header does not say the built-in prompt templates are outside the key:\n%s", text)
		}
	})
	t.Run("completion", func(t *testing.T) {
		_, groups := parseReport(t, report.Markdown, 1)
		// The incomplete run is not counted as one without structured findings.
		checkStatus(t, groups[0].sections[sectionStatus], 9, 8, 1, 0)
	})
	t.Run("rates", func(t *testing.T) {
		_, groups := parseReport(t, report.Markdown, 1)
		checkRates(t, groups[0].sections[sectionRates], Rate{5, 8}, Rate{3, 6}, Rate{2, 2}, Rate{3, 6}, Rate{1, 3})
	})
	t.Run("unmatched findings", func(t *testing.T) {
		_, groups := parseReport(t, report.Markdown, 1)
		checkValues(t, groups[0].sections[sectionUnmatched],
			map[string]string{"high": "2", "medium": "2", "low": "1", "沒有行號": "1"})
	})
	t.Run("per-case table", func(t *testing.T) {
		_, groups := parseReport(t, report.Markdown, 1)
		// id, kind, regions, hits of runs 1 to 3, unmatched; the finding
		// without a line is not an unmatched one.
		checkTable(t, groups[0].sections[sectionTable],
			"planted-two planted 2 2 1 0 3",
			"reverted-one reverted 1 1 - 1 0",
			"control-one control 1 0 1 0 2")
	})
	t.Run("signal", func(t *testing.T) {
		_, groups := parseReport(t, report.Markdown, 1)
		checkSignal(t, groups[0], "unknown")
	})
}

// signalTest is one result and the conclusion REQ-06 gives it.
type signalTest struct {
	name                  string
	in                    ReportInput
	recall, paired, alarm Rate // what the fixture is meant to score
	incomplete            bool
	want                  string
}

// rated is complete runs of a planted case p, a reverted case r and a control
// case c that points to p: p scores paired, r scores unpaired, c scores alarm.
// Each denominator is a multiple of runs, and a case whose denominator is 0 is
// left out. The hits fill the first runs; extra goes into every run of p.
func rated(runs int, paired, unpaired, alarm Rate, extra ...Finding) ReportInput {
	var cases []Case
	var slots [][]Slot
	add := func(c Case, hits int, extra ...Finding) {
		if len(c.Regions) == 0 {
			return
		}
		var reviews []Slot
		for range runs {
			n := min(hits, len(c.Regions))
			hits -= n
			reviews = append(reviews, reviewed(c, n, extra...))
		}
		cases, slots = append(cases, c), append(slots, slotsOf(modeSingle, c, reviews...))
	}
	add(regionCase("p", kindPlanted, paired.Den/runs), paired.Num, extra...)
	add(regionCase("r", kindReverted, unpaired.Den/runs), unpaired.Num)
	add(controlCase("c", "p", alarm.Den/runs), alarm.Num)
	return reportInput(runs, cases, slots...)
}

// lastUnstructured makes the last run of the case id one that completed without
// structured findings.
func lastUnstructured(in ReportInput, id string) ReportInput {
	slots := in.Result.Slots
	for i := range slots {
		if slots[i].CaseID == id && slots[i].Run == in.Runs {
			slots[i].Structured, slots[i].Findings = false, []Finding{}
		}
	}
	return in
}

// checkScored fails when the complete slots of in do not score as intended.
func checkScored(t *testing.T, in ReportInput, recall, paired, alarm Rate) {
	t.Helper()
	var runs []ScoredRun
	for _, s := range in.Result.Slots {
		if s.Complete {
			i := slices.IndexFunc(in.Cases, func(c Case) bool { return c.ID == s.CaseID })
			runs = append(runs, ScoredRun{Case: in.Cases[i], Findings: s.Findings})
		}
	}
	if got := Aggregate(runs); got.Recall != recall || got.Paired != paired || got.Alarm != alarm {
		t.Fatalf("the fixture scores recall %v, paired %v and alarm %v, want %v, %v and %v",
			got.Recall, got.Paired, got.Alarm, recall, paired, alarm)
	}
}

// TestReport_SignalAndFiles covers REQ-06 / S-12: the conclusion for each
// signal rule, and which file a complete or incomplete report goes to.
func TestReport_SignalAndFiles(t *testing.T) {
	oneMissing := rated(4, Rate{6, 8}, Rate{}, Rate{1, 4})
	last := len(oneMissing.Result.Slots) - 1
	oneMissing.Result.Slots[last] = Slot{CaseID: "c", Mode: modeSingle, Run: 4, Reason: reasonNotRun}

	stopped := rated(4, Rate{6, 8}, Rate{}, Rate{1, 4})
	stopped.Result.Stopped = stoppedCancelled

	tests := []signalTest{
		// The seven complete results of S-12, then its incomplete one.
		{name: "paired recall above alarm", in: rated(4, Rate{6, 8}, Rate{}, Rate{1, 4}),
			recall: Rate{6, 8}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: "yes"},
		{name: "paired recall equal to alarm", in: rated(4, Rate{2, 8}, Rate{}, Rate{1, 4}),
			recall: Rate{2, 8}, paired: Rate{2, 8}, alarm: Rate{1, 4}, want: "none"},
		{name: "paired recall below alarm", in: rated(4, Rate{1, 8}, Rate{}, Rate{2, 4}),
			recall: Rate{1, 8}, paired: Rate{1, 8}, alarm: Rate{2, 4}, want: "none"},
		{name: "no control case", in: rated(4, Rate{3, 4}, Rate{3, 4}, Rate{}), recall: Rate{6, 8}, want: "unknown"},
		{name: "no finding with a line", in: rated(4, Rate{0, 8}, Rate{}, Rate{0, 4}, noLineFinding("p-1.go")),
			recall: Rate{0, 8}, paired: Rate{0, 8}, alarm: Rate{0, 4}, want: "unknown"},
		{name: "only overall recall above alarm", in: rated(3, Rate{3, 6}, Rate{6, 6}, Rate{3, 6}),
			recall: Rate{9, 12}, paired: Rate{3, 6}, alarm: Rate{3, 6}, want: "none"},
		{name: "unstructured run of a control case", in: lastUnstructured(rated(4, Rate{6, 8}, Rate{}, Rate{1, 4}), "c"),
			recall: Rate{6, 8}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: "unknown"},
		{name: "one incomplete run", in: oneMissing,
			recall: Rate{6, 8}, paired: Rate{6, 8}, alarm: Rate{1, 3}, incomplete: true, want: "unknown"},

		{name: "no finding at all", in: rated(4, Rate{0, 8}, Rate{}, Rate{0, 4}),
			recall: Rate{0, 8}, paired: Rate{0, 8}, alarm: Rate{0, 4}, want: "unknown"},
		{name: "only unmatched findings with a line", in: rated(4, Rate{0, 8}, Rate{}, Rate{0, 4}, finding("p-1.go", 30)),
			recall: Rate{0, 8}, paired: Rate{0, 8}, alarm: Rate{0, 4}, want: "none"},
		{name: "only control cases", in: rated(4, Rate{}, Rate{}, Rate{1, 4}), alarm: Rate{1, 4}, want: "unknown"},
		{name: "no reverted case", in: rated(4, Rate{3, 4}, Rate{}, Rate{1, 4}),
			recall: Rate{3, 4}, paired: Rate{3, 4}, alarm: Rate{1, 4}, want: "yes"},
		{name: "above by less than a percent", in: rated(1, Rate{5, 11}, Rate{}, Rate{14, 31}),
			recall: Rate{5, 11}, paired: Rate{5, 11}, alarm: Rate{14, 31}, want: "yes"},
		{name: "stopped after every run completed", in: stopped,
			recall: Rate{6, 8}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: "yes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checkScored(t, tc.in, tc.recall, tc.paired, tc.alarm)
			report := BuildReport(tc.in)

			if want := []ModeSignal{{modeSingle, tc.want}}; !slices.Equal(report.Signals, want) {
				t.Errorf("Signals = %v, want %v", report.Signals, want)
			}
			if report.Complete == tc.incomplete {
				t.Errorf("Complete = %t, want %t", report.Complete, !tc.incomplete)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "QUALITY.md")
			want := path
			if tc.incomplete {
				want = filepath.Join(dir, "QUALITY.incomplete.md")
			}
			checkWritten(t, path, report, want)

			_, groups := parseReport(t, report.Markdown, 1)
			checkSignal(t, groups[0], tc.want)
			if got := strings.Contains(report.Markdown, "INCOMPLETE"); got != tc.incomplete {
				t.Errorf("report says INCOMPLETE = %t, want %t", got, tc.incomplete)
			}
		})
	}

	t.Run("incomplete leaves the report alone", func(t *testing.T) {
		dir := t.TempDir()
		path, sidecar := filepath.Join(dir, "QUALITY.md"), filepath.Join(dir, "QUALITY.incomplete.md")
		writeTestFile(t, path, "earlier complete report")
		writeTestFile(t, sidecar, "earlier incomplete report")

		checkWritten(t, path, Report{Markdown: "new text\n"}, sidecar, "QUALITY.md")
		if got, err := os.ReadFile(path); err != nil || string(got) != "earlier complete report" {
			t.Errorf("report path holds %q, %v; want it unchanged", got, err)
		}
	})

	t.Run("complete replaces both", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "QUALITY.md")
		writeTestFile(t, path, "earlier complete report")
		writeTestFile(t, filepath.Join(dir, "QUALITY.incomplete.md"), "earlier incomplete report")

		checkWritten(t, path, Report{Markdown: "new text\n", Complete: true}, path)
	})

	t.Run("failed write is returned", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing", "QUALITY.md")
		if _, err := WriteReport(path, Report{Markdown: "x", Complete: true}); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("WriteReport error = %v, want the missing directory", err)
		}
	})
}

// checkWritten writes r for path and checks that its text is in want, and that
// the directory holds nothing but want and others.
func checkWritten(t *testing.T, path string, r Report, want string, others ...string) {
	t.Helper()
	got, err := WriteReport(path, r)
	if err != nil || got != want {
		t.Errorf("WriteReport = %q, %v, want %q", got, err, want)
	}
	if text, err := os.ReadFile(want); err != nil || string(text) != r.Markdown {
		t.Errorf("%s holds %q, %v; want the report text", filepath.Base(want), text, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	wantNames := append([]string{filepath.Base(want)}, others...)
	slices.Sort(wantNames)
	if !slices.Equal(names, wantNames) {
		t.Errorf("directory holds %q, want %q", names, wantNames)
	}
}

// severityReport is the report of one planted run with a hit and the given
// unmatched findings.
func severityReport(unmatched ...Finding) Report {
	p, c := regionCase("p", kindPlanted, 1), controlCase("c", "p", 1)
	return BuildReport(reportInput(1, []Case{p, c},
		slotsOf(modeSingle, p, reviewed(p, 1, unmatched...)), slotsOf(modeSingle, c, reviewed(c, 0))))
}

var countLine = regexp.MustCompile(`^[-*|\s]*(\S.*?)\s*[：:|]\s*(\d+)[\s|]*$`)

// checkUnmatchedTotal checks that the counts by severity add up to want.
func checkUnmatchedTotal(t *testing.T, lines []string, want int) {
	t.Helper()
	total := 0
	for _, line := range lines {
		if m := countLine.FindStringSubmatch(line); m != nil && m[1] != "沒有行號" {
			n, err := strconv.Atoi(m[2])
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
	}
	if total != want {
		t.Errorf("the counts by severity add up to %d, want %d:\n%s", total, want, strings.Join(lines, "\n"))
	}
}

// TestReport_RulesWithoutScenarioRows covers the REQ-06 rules that S-11 and
// S-12 have no row for.
func TestReport_RulesWithoutScenarioRows(t *testing.T) {
	t.Run("one group per mode", func(t *testing.T) {
		p, c := regionCase("p", kindPlanted, 1), controlCase("c", "p", 1)
		in := reportInput(2, []Case{p, c},
			slotsOf(modeReflect, p, reviewed(p, 1), reviewed(p, 0, graded("low", "p-1.go", 30))),
			slotsOf(modeReflect, c, reviewed(c, 0), notReviewed("partial result")),
			slotsOf(modeSingle, p, reviewed(p, 1), reviewed(p, 1)),
			slotsOf(modeSingle, c, reviewed(c, 0), reviewed(c, 1)))
		in.Modes = []string{modeReflect, modeSingle}
		report := BuildReport(in)

		// The incomplete mode comes first and does not affect the next one.
		want := []ModeSignal{{modeReflect, "unknown"}, {modeSingle, "yes"}}
		if !slices.Equal(report.Signals, want) || report.Complete {
			t.Errorf("Signals = %v, Complete = %t, want %v and false", report.Signals, report.Complete, want)
		}
		header, groups := parseReport(t, report.Markdown, 2)
		if got := reportValue(t, header, "模式"); !regexp.MustCompile(`^reflect\W+single$`).MatchString(got) {
			t.Errorf("header modes = %q, want reflect and single", got)
		}
		for i, mode := range in.Modes {
			if !strings.Contains(groups[i].modeHeading, mode) {
				t.Errorf("heading above group %d is %q, want it to name %s", i+1, groups[i].modeHeading, mode)
			}
			checkSignal(t, groups[i], want[i].Signal)
		}
		reflect, single := groups[0].sections, groups[1].sections
		checkStatus(t, reflect[sectionStatus], 4, 3, 1, 0)
		checkStatus(t, single[sectionStatus], 4, 4, 0, 0)
		checkRates(t, reflect[sectionRates], Rate{1, 2}, Rate{1, 2}, Rate{}, Rate{1, 2}, Rate{0, 1})
		checkRates(t, single[sectionRates], Rate{2, 2}, Rate{2, 2}, Rate{}, Rate{2, 2}, Rate{1, 2})
		checkUnmatchedTotal(t, reflect[sectionUnmatched], 1)
		checkUnmatchedTotal(t, single[sectionUnmatched], 0)
		checkTable(t, reflect[sectionTable], "p planted 1 1 0 1", "c control 1 0 - 0")
		checkTable(t, single[sectionTable], "p planted 1 1 1 0", "c control 1 0 1 0")
	})

	t.Run("run without structured findings", func(t *testing.T) {
		p, c := regionCase("p", kindPlanted, 1), controlCase("c", "p", 1)
		unstructured := reviewed(p, 0)
		unstructured.Structured = false
		report := BuildReport(reportInput(2, []Case{p, c},
			slotsOf(modeSingle, p, unstructured, reviewed(p, 1)),
			slotsOf(modeSingle, c, reviewed(c, 0), reviewed(c, 0))))

		if !report.Complete {
			t.Error("Complete = false, want true: a run without structured findings is complete")
		}
		_, groups := parseReport(t, report.Markdown, 1)
		checkStatus(t, groups[0].sections[sectionStatus], 4, 4, 0, 1)
		checkRates(t, groups[0].sections[sectionRates], Rate{1, 2}, Rate{1, 2}, Rate{}, Rate{1, 2}, Rate{0, 2})
		checkTable(t, groups[0].sections[sectionTable], "p planted 1 none 1 0", "c control 1 0 0 0")
		checkSignal(t, groups[0], "unknown")
	})

	t.Run("unknown severity is counted", func(t *testing.T) {
		report := severityReport(graded("high", "o.go", 5), graded("critical", "o.go", 5),
			graded("critical", "o.go", 6), graded("", "o.go", 5))

		_, groups := parseReport(t, report.Markdown, 1)
		lines := groups[0].sections[sectionUnmatched]
		checkValues(t, lines, map[string]string{"high": "1", "沒有行號": "0"})
		checkUnmatchedTotal(t, lines, 4)
	})

	// Text from the model stays out of the report, so what a finding's file and
	// severity say cannot change a byte of it.
	t.Run("model text stays out", func(t *testing.T) {
		const file = "evil|`x`.go\n| forged | planted | 9 | 9 | 0 |\nsignal: yes"
		const severity = "worst|`y`\n## 訊號\n| forged | 1 |"
		plain := severityReport(graded("critical", "o.go", 5), noLineFinding("o.go"))
		hostile := severityReport(graded(severity, file, 5), noLineFinding(file))

		_, groups := parseReport(t, hostile.Markdown, 1)
		checkUnmatchedTotal(t, groups[0].sections[sectionUnmatched], 1)
		checkTable(t, groups[0].sections[sectionTable], "p planted 1 1 1", "c control 1 0 0")
		if hostile.Markdown != plain.Markdown {
			t.Errorf("the report depends on model text:\n%s\nwant:\n%s", hostile.Markdown, plain.Markdown)
		}
		for _, text := range []string{"critical", "o.go"} {
			if strings.Contains(plain.Markdown, text) {
				t.Errorf("the report holds the model text %q", text)
			}
		}
	})

	t.Run("incomplete runs show their reason", func(t *testing.T) {
		p, c := regionCase("p-case", kindPlanted, 1), regionCase("c-case", kindControl, 1)
		report := BuildReport(reportInput(2, []Case{p, c},
			slotsOf(modeSingle, p, reviewed(p, 1), notReviewed("partial result")),
			slotsOf(modeSingle, c, notReviewed(reasonNotStored), notReviewed(reasonNotRun))))

		_, groups := parseReport(t, report.Markdown, 1)
		lines := groups[0].sections[sectionStatus]
		for _, want := range [][2]string{
			{"p-case", "partial result"}, {"c-case", reasonNotStored}, {"c-case", reasonNotRun},
		} {
			if !slices.ContainsFunc(lines, func(line string) bool {
				return strings.Contains(line, want[0]) && strings.Contains(line, want[1])
			}) {
				t.Errorf("no line gives %q for %s:\n%s", want[1], want[0], strings.Join(lines, "\n"))
			}
		}
	})

	nothingScored := []struct {
		name       string
		in         ReportInput
		incomplete int
		rows       []string
	}{
		{name: "zero cases", in: reportInput(3, nil)},
		{
			name: "zero complete runs",
			in: reportInput(2, []Case{regionCase("p", kindPlanted, 1)},
				slotsOf(modeSingle, Case{ID: "p"}, notReviewed(reasonNotRun), notReviewed(reasonNotRun))),
			incomplete: 2,
			rows:       []string{"p planted 1 - - 0"},
		},
	}
	for _, tc := range nothingScored {
		t.Run(tc.name, func(t *testing.T) {
			_, groups := parseReport(t, BuildReport(tc.in).Markdown, 1)
			checkStatus(t, groups[0].sections[sectionStatus], tc.incomplete, 0, tc.incomplete, 0)
			checkRates(t, groups[0].sections[sectionRates], Rate{}, Rate{}, Rate{}, Rate{}, Rate{})
			checkTable(t, groups[0].sections[sectionTable], tc.rows...)
			checkSignal(t, groups[0], "unknown")
		})
	}

	t.Run("same input same text", func(t *testing.T) {
		var findings []Finding
		for _, severity := range []string{"low", "zeta", "medium", "alpha", "high", ""} {
			findings = append(findings, graded(severity, "o.go", 5))
		}
		first := severityReport(findings...).Markdown
		_, groups := parseReport(t, first, 1)
		checkUnmatchedTotal(t, groups[0].sections[sectionUnmatched], len(findings))
		for range 20 {
			if again := severityReport(findings...).Markdown; again != first {
				t.Fatalf("a second build differs:\n%s\nfirst:\n%s", again, first)
			}
		}
	})
}
