package qualityeval

import (
	"slices"
	"testing"
)

// TestScore_MatchTable covers REQ-03 / S-04: every row of the matching decision
// table, against the region internal/a.go lines 10 to 20, and a region matched
// by two findings.
func TestScore_MatchTable(t *testing.T) {
	regions := []Region{{File: "internal/a.go", StartLine: 10, EndLine: 20}}
	at := func(file string, line int) Finding {
		return Finding{File: file, Line: &line, Severity: "high"}
	}
	span := func(file string, line, end int) Finding {
		return Finding{File: file, Line: &line, EndLine: &end, Severity: "high"}
	}

	tests := []struct {
		name          string
		findings      []Finding
		wantHit       bool
		wantUnmatched int
		wantNoLine    int
	}{
		{name: "line inside region", findings: []Finding{at("internal/a.go", 15)}, wantHit: true},
		{name: "prefixed path overlapping one line", findings: []Finding{span("b/internal/a.go", 20, 30)}, wantHit: true},
		{name: "line after region", findings: []Finding{at("internal/a.go", 21)}, wantUnmatched: 1},
		{name: "range before region", findings: []Finding{span("internal/a.go", 5, 9)}, wantUnmatched: 1},
		{name: "other file", findings: []Finding{at("internal/b.go", 15)}, wantUnmatched: 1},
		{name: "no line", findings: []Finding{{File: "internal/a.go", Severity: "high"}}, wantNoLine: 1},
		{name: "end before start", findings: []Finding{span("internal/a.go", 15, 12)}, wantNoLine: 1},
		{name: "start below one", findings: []Finding{at("internal/a.go", 0)}, wantNoLine: 1},
		{name: "two findings on one region",
			findings: []Finding{at("internal/a.go", 12), span("internal/a.go", 18, 19)}, wantHit: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MatchFindings(regions, tc.findings)

			if want := []bool{tc.wantHit}; !slices.Equal(got.Hit, want) {
				t.Errorf("Hit = %v, want %v", got.Hit, want)
			}
			if len(got.Unmatched) != tc.wantUnmatched {
				t.Errorf("len(Unmatched) = %d, want %d", len(got.Unmatched), tc.wantUnmatched)
			}
			if got.NoLine != tc.wantNoLine {
				t.Errorf("NoLine = %d, want %d", got.NoLine, tc.wantNoLine)
			}
		})
	}

	t.Run("region matched twice counts once", func(t *testing.T) {
		got := Aggregate([]ScoredRun{{
			Case:     Case{Kind: kindPlanted, Regions: regions},
			Findings: []Finding{at("internal/a.go", 12), span("internal/a.go", 18, 19)},
		}})

		if want := (Rate{Num: 1, Den: 1}); got.Recall != want || got.Planted != want {
			t.Errorf("Recall = %+v, Planted = %+v, want both %+v", got.Recall, got.Planted, want)
		}
		if len(got.Unmatched) != 0 || got.NoLine != 0 {
			t.Errorf("Unmatched = %v, NoLine = %d, want none", got.Unmatched, got.NoLine)
		}
	})
}
