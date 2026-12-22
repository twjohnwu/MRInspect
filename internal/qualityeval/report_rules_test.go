package qualityeval

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// REQ-06: report rules without a scenario row. A report over nothing is not
// complete, so it never replaces an earlier report.
func TestReport_NothingRequested(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(in *ReportInput)
	}{
		{name: "negative runs", edit: func(in *ReportInput) { in.Runs = -1 }},
		{name: "zero runs", edit: func(in *ReportInput) { in.Runs = 0 }},
		{name: "zero cases", edit: func(in *ReportInput) { in.Cases, in.Result.Slots = nil, nil }},
		{name: "no modes", edit: func(in *ReportInput) { in.Modes = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := scenarioInput()
			tc.edit(&in)
			report := BuildReport(in)

			if report.Complete {
				t.Error("Complete = true with nothing requested")
			}
			var want []ModeSignal
			for _, mode := range in.Modes {
				want = append(want, ModeSignal{mode, signalUnknown})
			}
			if !slices.Equal(report.Signals, want) {
				t.Errorf("Signals = %v, want %v", report.Signals, want)
			}

			dir := t.TempDir()
			path := filepath.Join(dir, "QUALITY.md")
			writeTestFile(t, path, "earlier complete report")
			checkWritten(t, path, report, filepath.Join(dir, "QUALITY.incomplete.md"), "QUALITY.md")
			if got, err := os.ReadFile(path); err != nil || string(got) != "earlier complete report" {
				t.Errorf("report path holds %q, %v; want it unchanged", got, err)
			}
		})
	}
}

// headerLines builds the report of a scenario with the one header line h and
// returns its header.
func headerLines(t *testing.T, h HeaderLine) []string {
	t.Helper()
	in := scenarioInput()
	in.Header = []HeaderLine{h}
	header, _ := parseReport(t, BuildReport(in).Markdown, 1)
	return header
}

// REQ-06: report rules without a scenario row. Header names and values are
// printed as text on one line each.
func TestReport_HeaderText(t *testing.T) {
	for _, tc := range []struct {
		name string
		line HeaderLine
		want string
	}{
		{name: "markup in a value", line: HeaderLine{"provider", "<!-- <details> a&lt;b"},
			want: "- provider：&lt;!-- &lt;details&gt; a&amp;lt;b"},
		{name: "markup in a name", line: HeaderLine{"<details>&", "x"}, want: "- &lt;details&gt;&amp;：x"},
		{name: "bar and backtick", line: HeaderLine{"provider", "a|`b`"}, want: "- provider：a|`b`"},
		{name: "newline in a value", line: HeaderLine{"provider", "a\nsignal: yes\r## b"},
			want: "- provider：a signal: yes ## b"},
		{name: "newline in a name", line: HeaderLine{"pro\n## vider", "x"}, want: "- pro ## vider：x"},
		{name: "empty value", line: HeaderLine{"provider", ""}, want: "- provider：（未設定）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := headerLines(t, tc.line)
			if !slices.Contains(header, tc.want) {
				t.Errorf("header lacks the line %q:\n%s", tc.want, strings.Join(header, "\n"))
			}
		})
	}
}

// REQ-06: report rules without a scenario row.
func TestReport_TimeAndSlots(t *testing.T) {
	t.Run("time is printed in UTC", func(t *testing.T) {
		in := scenarioInput()
		in.Now = time.Date(2026, 12, 23, 5, 30, 0, 0, time.FixedZone("east", 8*60*60))
		header, _ := parseReport(t, BuildReport(in).Markdown, 1)
		if got := reportValue(t, header, "時間（UTC）"); got != "2026-12-22 21:30:00" {
			t.Errorf("time = %q, want 2026-12-22 21:30:00", got)
		}
	})

	t.Run("reverted and control cases can reach yes", func(t *testing.T) {
		in := withoutKind(fourRuns(0, 3, 1), kindPlanted)
		checkScored(t, in, Rate{3, 4}, Rate{1, 4})
		report := BuildReport(in)
		if want := []ModeSignal{{modeSingle, signalYes}}; !slices.Equal(report.Signals, want) || !report.Complete {
			t.Errorf("Signals = %v, Complete = %t, want %v and true", report.Signals, report.Complete, want)
		}
	})

	t.Run("missing slot", func(t *testing.T) {
		in := fourRuns(3, 3, 1)
		in.Result.Slots = in.Result.Slots[:len(in.Result.Slots)-1]
		report := BuildReport(in)
		if want := []ModeSignal{{modeSingle, signalUnknown}}; !slices.Equal(report.Signals, want) || report.Complete {
			t.Errorf("Signals = %v, Complete = %t, want %v and false", report.Signals, report.Complete, want)
		}
		_, groups := parseReport(t, report.Markdown, 1)
		checkStatus(t, groups[0].sections[sectionStatus], 12, 11, 1, 0)
	})

	t.Run("last of duplicate slots wins", func(t *testing.T) {
		p, c := regionCase("p", kindPlanted, 1), regionCase("c", kindControl, 1)
		hit := slotsOf(modeSingle, p, reviewed(p, 1))
		miss := slotsOf(modeSingle, p, reviewed(p, 0))
		control := slotsOf(modeSingle, c, reviewed(c, 0))
		for _, tc := range []struct {
			first, last []Slot
			recall      Rate
		}{{hit, miss, Rate{0, 1}}, {miss, hit, Rate{1, 1}}} {
			report := BuildReport(reportInput(1, []Case{p, c}, tc.first, tc.last, control))
			_, groups := parseReport(t, report.Markdown, 1)
			checkRates(t, groups[0].sections[sectionRates], tc.recall, tc.recall, Rate{}, Rate{0, 1})
		}
	})
}
