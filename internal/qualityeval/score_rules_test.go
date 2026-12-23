package qualityeval

import (
	"maps"
	"slices"
	"testing"
)

// finding is a high finding spanning the single line line of file.
func finding(file string, line int) Finding {
	return Finding{File: file, Line: &line, Severity: "high"}
}

// graded is finding with the given severity.
func graded(severity, file string, line int) Finding {
	f := finding(file, line)
	f.Severity = severity
	return f
}

// scoredCase is a case of kind with one region per file, each lines 10 to 20.
func scoredCase(kind string, files ...string) Case {
	c := Case{Kind: kind}
	for _, file := range files {
		c.Regions = append(c.Regions, Region{File: file, StartLine: 10, EndLine: 20})
	}
	return c
}

// TestScore_RulesWithoutScenarioRows covers the REQ-03 rules that the S-04
// table has no row for.
func TestScore_RulesWithoutScenarioRows(t *testing.T) {
	paths := []struct {
		name          string
		region, found string
		wantHit       bool
	}{
		{name: "dot slash prefix", region: "x.go", found: "./x.go", wantHit: true},
		{name: "a prefix", region: "x.go", found: "a/x.go", wantHit: true},
		{name: "a stripped once leaving b", region: "b/x.go", found: "a/b/x.go", wantHit: true},
		{name: "a not stripped twice", region: "x.go", found: "a/a/x.go"},
		{name: "b not stripped twice", region: "x.go", found: "b/b/x.go"},
		{name: "b then a not both stripped", region: "x.go", found: "b/a/x.go"},
		{name: "dot slash not stripped twice", region: "x.go", found: "././x.go"},
		{name: "dot slash then a", region: "x.go", found: "./a/x.go", wantHit: true},
		{name: "no other cleaning", region: "d/x.go", found: "d//x.go"},
		{name: "region path kept as written", region: "a/x.go", found: "x.go"},
	}
	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			regions := scoredCase(kindPlanted, tc.region).Regions
			got := MatchFindings(regions, []Finding{finding(tc.found, 15)})

			wantUnmatched := 1
			if tc.wantHit {
				wantUnmatched = 0
			}
			if want := []bool{tc.wantHit}; !slices.Equal(got.Hit, want) || len(got.Unmatched) != wantUnmatched {
				t.Errorf("Hit = %v, Unmatched = %v, want %v and %d unmatched", got.Hit, got.Unmatched, want, wantUnmatched)
			}
		})
	}

	t.Run("one finding over two regions", func(t *testing.T) {
		regions := []Region{
			{File: "x.go", StartLine: 1, EndLine: 5},
			{File: "x.go", StartLine: 8, EndLine: 9},
		}
		start, end := 5, 8
		got := MatchFindings(regions, []Finding{{File: "x.go", Line: &start, EndLine: &end}})

		if !slices.Equal(got.Hit, []bool{true, true}) || len(got.Unmatched) != 0 {
			t.Errorf("Hit = %v, Unmatched = %v, want both hit and none unmatched", got.Hit, got.Unmatched)
		}
	})

	t.Run("end line equal to line is usable", func(t *testing.T) {
		line := 15
		got := MatchFindings(scoredCase(kindPlanted, "x.go").Regions,
			[]Finding{{File: "x.go", Line: &line, EndLine: &line}})

		if !slices.Equal(got.Hit, []bool{true}) || got.NoLine != 0 {
			t.Errorf("Hit = %v, NoLine = %d, want hit and 0", got.Hit, got.NoLine)
		}
	})

	planted := scoredCase(kindPlanted, "x.go", "y.go")
	reverted := scoredCase(kindReverted, "z.go")
	control := scoredCase(kindControl, "c.go")
	noLine := Finding{File: "x.go", Severity: "high"}

	tests := []struct {
		name                                     string
		runs                                     []ScoredRun
		wantRecall, wantPlanted, wantRev, wantAl Rate
		wantUnmatched                            map[string]int
		wantNoLine                               int
	}{
		{
			name: "two cases times three runs",
			runs: []ScoredRun{
				{Case: planted, Findings: []Finding{finding("x.go", 15), finding("y.go", 15)}},
				{Case: planted, Findings: []Finding{finding("x.go", 15)}},
				{Case: planted},
				{Case: reverted, Findings: []Finding{finding("z.go", 15)}},
				{Case: reverted, Findings: []Finding{finding("z.go", 15)}},
				{Case: reverted},
			},
			wantRecall: Rate{5, 9}, wantPlanted: Rate{3, 6}, wantRev: Rate{2, 3},
		},
		{
			name: "control only is the alarm rate",
			runs: []ScoredRun{
				{Case: control, Findings: []Finding{finding("c.go", 15), finding("c.go", 16)}},
				{Case: control},
			},
			wantAl: Rate{1, 2},
		},
		{
			name:       "planted only has no alarm or reverted chances",
			runs:       []ScoredRun{{Case: planted}},
			wantRecall: Rate{0, 2}, wantPlanted: Rate{0, 2},
		},
		{
			name: "unmatched by severity as written and no line summed",
			runs: []ScoredRun{
				{Case: planted, Findings: []Finding{noLine, graded("low", "x.go", 30), graded("", "x.go", 30)}},
				{Case: control, Findings: []Finding{noLine, noLine, graded("High", "c.go", 30), graded("low", "c.go", 30)}},
			},
			wantRecall: Rate{0, 2}, wantPlanted: Rate{0, 2}, wantAl: Rate{0, 1},
			wantUnmatched: map[string]int{"low": 2, "": 1, "High": 1},
			wantNoLine:    3,
		},
		{
			// The completed runs of S-11; its ninth run did not complete.
			name: "report scenario numbers",
			runs: []ScoredRun{
				{Case: planted, Findings: []Finding{finding("x.go", 15), finding("y.go", 15),
					graded("high", "x.go", 30), graded("high", "x.go", 30), graded("low", "x.go", 30), noLine}},
				{Case: planted, Findings: []Finding{finding("x.go", 15)}},
				{Case: planted},
				{Case: reverted, Findings: []Finding{finding("z.go", 15)}},
				{Case: reverted, Findings: []Finding{finding("z.go", 15)}},
				{Case: control, Findings: []Finding{finding("c.go", 15), graded("medium", "c.go", 30)}},
				{Case: control, Findings: []Finding{graded("medium", "c.go", 30)}},
				{Case: control},
			},
			wantRecall: Rate{5, 8}, wantPlanted: Rate{3, 6}, wantRev: Rate{2, 2}, wantAl: Rate{1, 3},
			wantUnmatched: map[string]int{"high": 2, "medium": 2, "low": 1},
			wantNoLine:    1,
		},
		{name: "no runs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Aggregate(tc.runs)

			rates := []Rate{got.Recall, got.Planted, got.Reverted, got.Alarm}
			want := []Rate{tc.wantRecall, tc.wantPlanted, tc.wantRev, tc.wantAl}
			if !slices.Equal(rates, want) {
				t.Errorf("recall, planted, reverted, alarm = %v, want %v", rates, want)
			}
			if !maps.Equal(got.Unmatched, tc.wantUnmatched) {
				t.Errorf("Unmatched = %v, want %v", got.Unmatched, tc.wantUnmatched)
			}
			if got.NoLine != tc.wantNoLine {
				t.Errorf("NoLine = %d, want %d", got.NoLine, tc.wantNoLine)
			}
		})
	}
}

// REQ-03: the paired set is every defect case that a control case in the case
// list points to, whether or not that control has a complete run.
func TestScore_PairedFromCaseList(t *testing.T) {
	named := func(id, kind, pairsWith string) Case {
		c := scoredCase(kind, id+".go")
		c.ID, c.PairsWith = id, pairsWith
		return c
	}
	p, q := named("p", kindPlanted, ""), named("q", kindReverted, "")
	cp, cq := named("cp", kindControl, "p"), named("cq", kindControl, "q")
	hit := ScoredRun{Case: p, Findings: []Finding{finding("p.go", 15)}}
	miss := ScoredRun{Case: q}
	quiet := ScoredRun{Case: cp}

	for _, tc := range []struct {
		name                  string
		cases                 []Case
		runs                  []ScoredRun
		wantPaired, wantAlarm Rate
	}{
		{name: "control of one pair has no complete run", cases: []Case{p, q, cp, cq},
			runs: []ScoredRun{hit, hit, miss, miss, quiet}, wantPaired: Rate{2, 4}, wantAlarm: Rate{0, 1}},
		{name: "only control has no complete run", cases: []Case{p, cp},
			runs: []ScoredRun{hit, hit}, wantPaired: Rate{2, 2}},
		{name: "target with no complete run", cases: []Case{p, q, cp, cq},
			runs: []ScoredRun{hit, quiet}, wantPaired: Rate{1, 1}, wantAlarm: Rate{0, 1}},
		{name: "pairs_with on a case that is not a control", cases: []Case{p, named("x", kindPlanted, "p")},
			runs: []ScoredRun{hit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := AggregateFor(tc.cases, tc.runs)
			if got.Paired != tc.wantPaired || got.Alarm != tc.wantAlarm {
				t.Errorf("paired, alarm = %v, %v, want %v, %v", got.Paired, got.Alarm, tc.wantPaired, tc.wantAlarm)
			}
		})
	}
}

// REQ-03: without a case list, Aggregate takes the pairing from the cases of the
// runs.
func TestScore_PairedRate(t *testing.T) {
	named := func(id, kind, pairsWith string, files ...string) Case {
		c := scoredCase(kind, files...)
		c.ID, c.PairsWith = id, pairsWith
		return c
	}
	planted := ScoredRun{Case: named("p", kindPlanted, "", "x.go", "y.go"), Findings: []Finding{finding("x.go", 15)}}
	missed := ScoredRun{Case: planted.Case}
	reverted := ScoredRun{Case: named("r", kindReverted, "", "z.go"), Findings: []Finding{finding("z.go", 15)}}
	control := func(id, pairsWith string) ScoredRun {
		return ScoredRun{Case: named(id, kindControl, pairsWith, "c.go"), Findings: []Finding{finding("c.go", 15)}}
	}

	for _, tc := range []struct {
		name                          string
		runs                          []ScoredRun
		wantRecall, wantPaired, wantA Rate
	}{
		{name: "control after its case", runs: []ScoredRun{planted, missed, reverted, control("c", "p")},
			wantRecall: Rate{2, 5}, wantPaired: Rate{1, 4}, wantA: Rate{1, 1}},
		{name: "control before its case", runs: []ScoredRun{control("c", "p"), planted, missed, reverted},
			wantRecall: Rate{2, 5}, wantPaired: Rate{1, 4}, wantA: Rate{1, 1}},
		{name: "reverted case", runs: []ScoredRun{planted, reverted, control("c", "r")},
			wantRecall: Rate{2, 3}, wantPaired: Rate{1, 1}, wantA: Rate{1, 1}},
		{name: "two controls on one case", runs: []ScoredRun{planted, control("c", "p"), control("d", "p"), control("d", "p")},
			wantRecall: Rate{1, 2}, wantPaired: Rate{1, 2}, wantA: Rate{3, 3}},
		{name: "two controls on two cases", runs: []ScoredRun{planted, reverted, control("c", "p"), control("d", "r")},
			wantRecall: Rate{2, 3}, wantPaired: Rate{2, 3}, wantA: Rate{2, 2}},
		{name: "case absent from the runs", runs: []ScoredRun{planted, control("c", "gone")},
			wantRecall: Rate{1, 2}, wantA: Rate{1, 1}},
		{name: "control that points to nothing", runs: []ScoredRun{{Case: scoredCase(kindPlanted, "x.go")}, control("c", "")},
			wantRecall: Rate{0, 1}, wantA: Rate{1, 1}},
		{name: "no control", runs: []ScoredRun{planted, reverted}, wantRecall: Rate{2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Aggregate(tc.runs)
			if got.Recall != tc.wantRecall || got.Paired != tc.wantPaired || got.Alarm != tc.wantA {
				t.Errorf("recall, paired, alarm = %v, %v, %v, want %v, %v, %v",
					got.Recall, got.Paired, got.Alarm, tc.wantRecall, tc.wantPaired, tc.wantA)
			}
		})
	}
}
