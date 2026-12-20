package mcpserver

import (
	"strings"
	"unicode"

	"mrinspect/internal/reviewer"
)

// stripControl removes the characters that can hide or reorder text on a
// terminal or in a viewer: control characters other than \n and \t, Unicode
// format characters (category Cf: bidi overrides and isolates, zero-width
// characters, the byte order mark) and the line and paragraph separators
// U+2028 and U+2029.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !isHiddenRune(r) {
			return r
		}
		return -1
	}, s)
}

// stripLineControl is stripControl for single-line values: \n and \t go too.
func stripLineControl(s string) string {
	return strings.Map(func(r rune) rune {
		if isHiddenRune(r) || r == '\n' || r == '\t' {
			return -1
		}
		return r
	}, s)
}

// isHiddenRune reports whether r is one of the characters stripControl drops.
func isHiddenRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// toItems returns a copy of in with stripLineControl applied to every string
// field and every ReportedBy element: item strings are single-line values; only
// review_text keeps \n and \t. A non-nil input never yields nil.
func toItems(in []reviewer.BlockFinding) []reviewer.BlockFinding {
	if in == nil {
		return nil
	}
	out := make([]reviewer.BlockFinding, len(in))
	for i, f := range in {
		f.Title = stripLineControl(f.Title)
		f.Severity = stripLineControl(f.Severity)
		f.Rationale = stripLineControl(f.Rationale)
		f.File = stripLineControl(f.File)
		f.Category = stripLineControl(f.Category)
		f.Suggestion = stripLineControl(f.Suggestion)
		if f.ReportedBy != nil {
			by := make([]string, len(f.ReportedBy))
			for j, r := range f.ReportedBy {
				by[j] = stripLineControl(r)
			}
			f.ReportedBy = by
		}
		out[i] = f
	}
	return out
}
