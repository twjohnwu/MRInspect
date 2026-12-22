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
