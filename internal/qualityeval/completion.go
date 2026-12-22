package qualityeval

import (
	"fmt"
	"strings"
)

// Texts the review flow itself writes into the review text, each at the start
// of a line of its own and HTML-escaped as the tool returns it. The first two
// name files left out of the review; the third says multi ran as a single review.
const (
	markerDroppedForBudget = "_Dropped for diff size budget: "
	markerDiffUnavailable  = "_Not reviewed (diff unavailable from GitLab): "
	markerSingleFallback   = "&gt; MRInspect degradation: "
)

// The footer lines that say nothing about completion.
const (
	footerRule       = "---"
	footerProvenance = "RAG provenance: "
)

// reviewFacts is what decides whether one review is complete.
type reviewFacts struct {
	mode                       string
	toolError                  string // empty when the tool returned a result
	requests, failed, expected int

	// From the tool result; not looked at after a tool error.
	partial    bool
	structured bool
	text       string
}

// incompleteReason applies the completion rules (REQ-02). It returns "" for a
// complete review, and otherwise every rule that failed. No model text gets
// into it.
func incompleteReason(f reviewFacts) string {
	var reasons []string
	add := func(failed bool, reason string) {
		if failed {
			reasons = append(reasons, reason)
		}
	}
	add(f.toolError != "", "tool error: "+f.toolError)
	add(f.failed > 0, fmt.Sprintf("request failed: %d of %d", f.failed, f.requests))
	// Nothing expected means the lanes could not be counted, which no number
	// of requests makes right.
	add(f.expected == 0 || f.requests != f.expected, fmt.Sprintf("request count %d, want %d", f.requests, f.expected))
	if f.toolError == "" {
		m := readFooter(f.text)
		multi := f.mode == modeMulti
		add(f.partial, "partial result")
		add(multi && !f.structured, "no structured findings")
		add(multi && m.singleFallback, "multi ran as a single review")
		add(m.dropped, "files dropped for the diff size budget")
		add(m.unavailable, "diff unavailable for some files")
	}
	return strings.Join(reasons, "; ")
}

// footerMarkers says which markers the footer of a review text holds.
type footerMarkers struct {
	dropped, unavailable, singleFallback bool
}

// readFooter reads the footer from the last line upward and stops at the first
// line the review flow does not write there. The text above it is the model's,
// where the same words mean nothing. A model reply that ends in a marker line
// cannot be told from a footer and counts as one: that costs a repeated review,
// not a wrong number.
func readFooter(text string) footerMarkers {
	var m footerMarkers
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		switch line := lines[i]; {
		case strings.TrimSpace(line) == "", line == footerRule, strings.HasPrefix(line, footerProvenance):
		case strings.HasPrefix(line, markerDroppedForBudget):
			m.dropped = true
		case strings.HasPrefix(line, markerDiffUnavailable):
			m.unavailable = true
		case strings.HasPrefix(line, markerSingleFallback):
			m.singleFallback = true
		default:
			return m
		}
	}
	return m
}
