package qualityeval

import "strings"

// Finding is one finding of a review run, as scored and as stored in the state
// file. Line and EndLine are nil when the review gave none.
type Finding struct {
	File     string `json:"file"`
	Line     *int   `json:"line"`
	EndLine  *int   `json:"end_line"`
	Severity string `json:"severity"`
}

// Match is how one run's findings fall on the regions of its case.
type Match struct {
	Hit       []bool    // per region, in the order given
	Unmatched []Finding // findings with a usable line that match no region
	NoLine    int       // findings without a usable line
}

// MatchFindings matches the findings of one run against its case's regions. A
// region is hit, once, when a finding in the same file shares at least one line
// with it; severity does not matter. A finding with no line, a line below 1 or
// an end before its line is counted in NoLine and matches nothing.
func MatchFindings(regions []Region, findings []Finding) Match {
	m := Match{Hit: make([]bool, len(regions))}
	for _, f := range findings {
		start, end, ok := lineRange(f)
		if !ok {
			m.NoLine++
			continue
		}
		file := findingPath(f.File)
		matched := false
		for i, r := range regions {
			if file == r.File && start <= r.EndLine && end >= r.StartLine {
				m.Hit[i], matched = true, true
			}
		}
		if !matched {
			m.Unmatched = append(m.Unmatched, f)
		}
	}
	return m
}

// lineRange is the inclusive line range of f; ok is false when f has no usable
// line.
func lineRange(f Finding) (start, end int, ok bool) {
	if f.Line == nil || *f.Line < 1 {
		return 0, 0, false
	}
	if f.EndLine == nil {
		return *f.Line, *f.Line, true
	}
	return *f.Line, *f.EndLine, *f.EndLine >= *f.Line
}

// findingPath drops one leading "./" and then one leading "a/" or "b/".
func findingPath(file string) string {
	file = strings.TrimPrefix(file, "./")
	if rest, ok := strings.CutPrefix(file, "a/"); ok {
		return rest
	}
	return strings.TrimPrefix(file, "b/")
}

// ScoredRun is one completed run and the case it reviewed.
type ScoredRun struct {
	Case     Case
	Findings []Finding
}

// Rate is a count of hits out of the chances to hit. The unit is one region in
// one completed run: Den is regions times completed runs of their case, and Num
// is how many of those were hit. A Den of 0 means there was no chance.
type Rate struct {
	Num, Den int
}

// add sums other into r.
func (r *Rate) add(other Rate) {
	r.Num += other.Num
	r.Den += other.Den
}

// Score sums the completed runs of one mode.
type Score struct {
	// Recall is over the defects (regions) of planted and reverted cases;
	// Planted and Reverted are the same over the cases of that kind only. The
	// denominator of each is defects times completed runs of their case.
	Recall, Planted, Reverted Rate
	// Paired is the same as Recall, but only over the cases that a control case
	// in the case list points to with PairsWith.
	Paired Rate
	// Alarm is the same over the regions of control cases.
	Alarm Rate
	// Unmatched counts, by severity as written, the findings with a usable line
	// that match no region of their case. The unit is one finding in one run,
	// over the runs of every case; it has no denominator.
	Unmatched map[string]int
	// NoLine counts the findings without a usable line, in the same unit.
	NoLine int
}

// pairedIDs is the set of case ids that the control cases among cases point to.
func pairedIDs(cases []Case) map[string]bool {
	ids := map[string]bool{}
	for _, c := range cases {
		if c.Kind == kindControl && c.PairsWith != "" {
			ids[c.PairsWith] = true
		}
	}
	return ids
}

// Aggregate is AggregateFor with the cases of the runs as the case list.
func Aggregate(runs []ScoredRun) Score {
	cases := make([]Case, len(runs))
	for i, run := range runs {
		cases[i] = run.Case
	}
	return AggregateFor(cases, runs)
}

// AggregateFor scores the completed runs. Each run adds its case's regions to
// the denominators of the case's kind, even when it has no findings. A case of
// any other kind adds only to Unmatched and NoLine. The pairing comes from cases,
// so a control case without a completed run still pairs its target.
func AggregateFor(cases []Case, runs []ScoredRun) Score {
	paired := pairedIDs(cases)

	s := Score{Unmatched: map[string]int{}}
	for _, run := range runs {
		m := MatchFindings(run.Case.Regions, run.Findings)
		hits := Rate{Den: len(m.Hit)}
		for _, hit := range m.Hit {
			if hit {
				hits.Num++
			}
		}
		var pairedHits Rate // none unless a control case points to this one
		if paired[run.Case.ID] {
			pairedHits = hits
		}
		switch run.Case.Kind {
		case kindPlanted:
			s.Recall.add(hits)
			s.Planted.add(hits)
			s.Paired.add(pairedHits)
		case kindReverted:
			s.Recall.add(hits)
			s.Reverted.add(hits)
			s.Paired.add(pairedHits)
		case kindControl:
			s.Alarm.add(hits)
		}
		for _, f := range m.Unmatched {
			s.Unmatched[f.Severity]++
		}
		s.NoLine += m.NoLine
	}
	return s
}
