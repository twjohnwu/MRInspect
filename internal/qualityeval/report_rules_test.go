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
		in := rated(4, Rate{}, Rate{3, 4}, Rate{1, 4})
		in.Cases[1].PairsWith = "r"
		checkScored(t, in, Rate{3, 4}, Rate{3, 4}, Rate{1, 4})
		report := BuildReport(in)
		if want := []ModeSignal{{modeSingle, signalYes}}; !slices.Equal(report.Signals, want) || !report.Complete {
			t.Errorf("Signals = %v, Complete = %t, want %v and true", report.Signals, report.Complete, want)
		}
	})

	t.Run("missing slot", func(t *testing.T) {
		in := rated(4, Rate{3, 4}, Rate{3, 4}, Rate{1, 4})
		in.Result.Slots = in.Result.Slots[:len(in.Result.Slots)-1]
		report := BuildReport(in)
		if want := []ModeSignal{{modeSingle, signalUnknown}}; !slices.Equal(report.Signals, want) || report.Complete {
			t.Errorf("Signals = %v, Complete = %t, want %v and false", report.Signals, report.Complete, want)
		}
		_, groups := parseReport(t, report.Markdown, 1)
		checkStatus(t, groups[0].sections[sectionStatus], 12, 11, 1, 0)
	})

	t.Run("last of duplicate slots wins", func(t *testing.T) {
		p, c := regionCase("p", kindPlanted, 1), controlCase("c", "p", 1)
		hit := slotsOf(modeSingle, p, reviewed(p, 1))
		miss := slotsOf(modeSingle, p, reviewed(p, 0))
		control := slotsOf(modeSingle, c, reviewed(c, 0))
		for _, tc := range []struct {
			first, last []Slot
			recall      Rate
		}{{hit, miss, Rate{0, 1}}, {miss, hit, Rate{1, 1}}} {
			report := BuildReport(reportInput(1, []Case{p, c}, tc.first, tc.last, control))
			_, groups := parseReport(t, report.Markdown, 1)
			checkRates(t, groups[0].sections[sectionRates], tc.recall, tc.recall, Rate{}, tc.recall, Rate{0, 1})
		}
	})
}

// REQ-06: signal rules without a scenario row. Only the control cases and the
// cases they point to decide the signal.
func TestReport_PairedSignal(t *testing.T) {
	for _, tc := range []signalTest{
		{name: "overall recall below alarm", in: rated(3, Rate{3, 6}, Rate{0, 6}, Rate{2, 6}),
			recall: Rate{3, 12}, paired: Rate{3, 6}, alarm: Rate{2, 6}, want: signalYes},
		{name: "no defect case is paired", in: rated(4, Rate{}, Rate{3, 4}, Rate{1, 4}),
			recall: Rate{3, 4}, alarm: Rate{1, 4}, want: signalUnknown},
		{name: "unstructured run of an unpaired case", in: lastUnstructured(rated(4, Rate{6, 8}, Rate{3, 4}, Rate{1, 4}), "r"),
			recall: Rate{9, 12}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: signalYes},
		{name: "unstructured run of a paired case", in: lastUnstructured(rated(4, Rate{6, 8}, Rate{3, 4}, Rate{1, 4}), "p"),
			recall: Rate{9, 12}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: signalUnknown},
		{name: "unstructured run of a control case", in: lastUnstructured(rated(4, Rate{6, 8}, Rate{3, 4}, Rate{1, 4}), "c"),
			recall: Rate{9, 12}, paired: Rate{6, 8}, alarm: Rate{1, 4}, want: signalUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkScored(t, tc.in, tc.recall, tc.paired, tc.alarm)
			report := BuildReport(tc.in)
			if want := []ModeSignal{{modeSingle, tc.want}}; !slices.Equal(report.Signals, want) || !report.Complete {
				t.Errorf("Signals = %v, Complete = %t, want %v and true", report.Signals, report.Complete, want)
			}
			_, groups := parseReport(t, report.Markdown, 1)
			checkSignal(t, groups[0], tc.want)
		})
	}

	// The last control run of one mode is without structured findings, once as a
	// complete run and once as an incomplete one, which is not counted as such.
	for _, tc := range []struct {
		name                                  string
		complete                              bool
		wantDone, wantMissing, wantUnstructed int
	}{
		{name: "complete run in one mode", complete: true, wantDone: 12, wantUnstructed: 1},
		{name: "incomplete run in one mode", wantDone: 11, wantMissing: 1},
	} {
		for _, modes := range [][]string{{modeReflect, modeSingle}, {modeSingle, modeReflect}} {
			t.Run(tc.name+", "+modes[0]+" first", func(t *testing.T) {
				in := rated(4, Rate{3, 4}, Rate{3, 4}, Rate{1, 4})
				other := lastUnstructured(rated(4, Rate{3, 4}, Rate{3, 4}, Rate{1, 4}), "c").Result.Slots
				for i := range other {
					other[i].Mode = modeReflect
				}
				other[len(other)-1].Complete = tc.complete
				in.Modes, in.Result.Slots = modes, slices.Concat(in.Result.Slots, other)

				report := BuildReport(in)
				_, groups := parseReport(t, report.Markdown, 2)
				for i, mode := range modes {
					want, status := signalYes, groups[i].sections[sectionStatus]
					if mode == modeReflect {
						want = signalUnknown
						checkStatus(t, status, 12, tc.wantDone, tc.wantMissing, tc.wantUnstructed)
					} else {
						checkStatus(t, status, 12, 12, 0, 0)
					}
					if got := report.Signals[i]; got != (ModeSignal{mode, want}) {
						t.Errorf("signal %d = %v, want %s for %s", i+1, got, want, mode)
					}
				}
			})
		}
	}
}

// REQ-03: the report pairs from the case list, so a run that stopped before a
// control case still counts its target, and prints what AggregateFor scores.
func TestReport_PairedFromCaseList(t *testing.T) {
	p, q := regionCase("p", kindPlanted, 1), regionCase("q", kindReverted, 1)
	cp, cq := controlCase("cp", "p", 1), controlCase("cq", "q", 1)
	hits := func() []Slot { return slotsOf(modeSingle, p, reviewed(p, 1), reviewed(p, 1)) }
	unsent := func(c Case) []Slot {
		return slotsOf(modeSingle, c, notReviewed(reasonNotRun), notReviewed(reasonNotRun))
	}

	for _, tc := range []struct {
		name string
		in   ReportInput
		want string
	}{
		{name: "control of one pair has no complete run", want: "2/4（50%）",
			in: reportInput(2, []Case{p, q, cp, cq}, hits(),
				slotsOf(modeSingle, q, reviewed(q, 0), reviewed(q, 0)),
				slotsOf(modeSingle, cp, reviewed(cp, 0), reviewed(cp, 0)), unsent(cq))},
		{name: "only control has no complete run", want: "2/2（100%）",
			in: reportInput(2, []Case{p, cp}, hits(), unsent(cp))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := BuildReport(tc.in)
			_, groups := parseReport(t, report.Markdown, 1)
			printed := reportValue(t, groups[0].sections[sectionRates], "配對題 recall")

			var runs []ScoredRun
			for _, s := range tc.in.Result.Slots {
				if s.Complete {
					i := slices.IndexFunc(tc.in.Cases, func(c Case) bool { return c.ID == s.CaseID })
					runs = append(runs, ScoredRun{Case: tc.in.Cases[i], Findings: s.Findings})
				}
			}
			scored := shownFraction(AggregateFor(tc.in.Cases, runs).Paired)

			if printed != tc.want || scored != tc.want {
				t.Errorf("report prints %q and AggregateFor scores %q, want %q", printed, scored, tc.want)
			}
			if want := []ModeSignal{{modeSingle, signalUnknown}}; !slices.Equal(report.Signals, want) {
				t.Errorf("Signals = %v, want %v", report.Signals, want)
			}
		})
	}
}

// REQ-06: the lines of the rates section, in the order of the spec.
func TestReport_RateLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   ReportInput
		want []string
	}{
		{name: "every rate has chances", in: rated(3, Rate{2, 6}, Rate{6, 6}, Rate{3, 6}), want: []string{
			"- 整體 recall：8/12（67%）", "- planted：2/6（33%）", "- reverted：6/6（100%）",
			"- 配對題 recall：2/6（33%）", "- 警報率：3/6（50%）"}},
		{name: "no defect case is paired", in: rated(4, Rate{}, Rate{3, 4}, Rate{1, 4}), want: []string{
			"- 整體 recall：3/4（75%）", "- planted：n/a", "- reverted：3/4（75%）",
			"- 配對題 recall：n/a", "- 警報率：1/4（25%）"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, groups := parseReport(t, BuildReport(tc.in).Markdown, 1)
			got := slices.DeleteFunc(groups[0].sections[sectionRates], func(line string) bool { return line == "" })
			if !slices.Equal(got, tc.want) {
				t.Errorf("rates section = %q, want %q", got, tc.want)
			}
		})
	}
}
