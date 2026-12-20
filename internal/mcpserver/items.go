package mcpserver

import (
	"strings"
	"unicode"

	"mrinspect/internal/reviewer"
)

// stripControl removes control characters other than \n and \t.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// toItems returns a copy of in with stripControl applied to every string field
// and every ReportedBy element. A non-nil input never yields nil.
func toItems(in []reviewer.BlockFinding) []reviewer.BlockFinding {
	if in == nil {
		return nil
	}
	out := make([]reviewer.BlockFinding, len(in))
	for i, f := range in {
		f.Title = stripControl(f.Title)
		f.Severity = stripControl(f.Severity)
		f.Rationale = stripControl(f.Rationale)
		f.File = stripControl(f.File)
		f.Category = stripControl(f.Category)
		f.Suggestion = stripControl(f.Suggestion)
		if f.ReportedBy != nil {
			by := make([]string, len(f.ReportedBy))
			for j, r := range f.ReportedBy {
				by[j] = stripControl(r)
			}
			f.ReportedBy = by
		}
		out[i] = f
	}
	return out
}
