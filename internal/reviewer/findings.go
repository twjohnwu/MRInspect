package reviewer

import (
	"encoding/json"
	"strings"
	"unicode"

	"mrinspect/internal/lane"
)

const (
	// findingsSeparator marks the boundary before structured findings JSON.
	findingsSeparator = "MRINSPECT-FINDINGS-JSON"

	// singleFindingsContract tells single-review models how to emit structured findings.
	singleFindingsContract = "\n\nAfter the complete markdown review above, append a machine-readable copy of the findings. Output one line containing only the token MRINSPECT-FINDINGS-JSON, then exactly one fenced code block opened with three backticks followed by json and closed with three backticks, and nothing after the closing fence. Write that token line exactly once in your whole reply and never inside a code block. The block must hold one JSON object of the form {\"laneId\":\"single\",\"findings\":[...]}. Each finding has the required string fields \"title\", \"severity\" (one of \"high\", \"medium\", \"low\") and \"rationale\", and the optional fields \"file\" (string), \"line\" and \"endLine\" (integers), \"category\" and \"suggestion\" (strings). List the findings in the same order as the rows of the Findings table, one finding per row. If the review has no findings, use an empty array."
)

// FindingsResult is the structured-findings outcome of one review generation.
type FindingsResult struct {
	Findings  []lane.MergedFinding
	Available bool
	Partial   bool
	// reason says why Available is false; callers log it, pure code never does.
	reason string
	// tailDropped is true when an unusable tail was cut from the posted review text.
	tailDropped bool
}

const (
	reasonNoSeparator        = "no_separator"
	reasonMultipleSeparators = "multiple_separators"
	reasonBadFence           = "bad_fence"
	reasonParseFailed        = "parse_failed"
	reasonInvalidJSON        = "invalid_json"

	codeFence  = "```"
	tildeFence = "~~~"
	singleLane = "single"
)

// splitSingleReply separates the findings tail from a single-mode reply.
// It is pure: the caller logs reason. When the tail is unusable and is
// recognisably a findings tail (empty, or opening with a bare or json code
// fence), the review text is the text before the separator and tailDropped is
// set. Every other unusable reply keeps the complete raw reply as review text.
func splitSingleReply(raw string) (reviewText string, res FindingsResult, reason string) {
	fail := func(why string) (string, FindingsResult, string) {
		return raw, FindingsResult{reason: why}, why
	}

	lines := strings.Split(raw, "\n")
	sepAt, seps, offset, sepOffset := -1, 0, 0, 0
	for i, line := range lines {
		if strings.TrimSpace(strings.TrimSuffix(line, "\r")) == findingsSeparator {
			if seps == 0 {
				sepAt, sepOffset = i, offset
			}
			seps++
		}
		offset += len(line) + 1
	}
	switch {
	case seps == 0:
		return fail(reasonNoSeparator)
	case seps > 1:
		return fail(reasonMultipleSeparators)
	}

	tail := strings.Split(strings.TrimSpace(strings.Join(lines[sepAt+1:], "\n")), "\n")
	for i := range tail {
		tail[i] = strings.TrimSuffix(tail[i], "\r")
	}
	// failTail reports an unusable tail; a findings-shaped tail is dropped from the review text.
	failTail := func(why string) (string, FindingsResult, string) {
		if !isFindingsTail(tail) {
			return fail(why)
		}
		text := strings.TrimRightFunc(raw[:sepOffset], unicode.IsSpace)
		return text, FindingsResult{reason: why, tailDropped: true}, why
	}
	body, ok := fencedBody(tail)
	if !ok {
		return failTail(reasonBadFence)
	}

	payload := strings.TrimSpace(body)
	if len(payload) > lane.DefaultMaxResponseBytes {
		return failTail(reasonParseFailed)
	}
	if !strings.HasPrefix(payload, "{") || !json.Valid([]byte(payload)) {
		return failTail(reasonInvalidJSON)
	}

	parsed, err := lane.Parse(payload, lane.ParseLimits{
		MaxResponseBytes: lane.DefaultMaxResponseBytes,
		MaxFindings:      lane.DefaultMaxFindings,
		MaxJSONDepth:     lane.DefaultMaxJSONDepth,
		MaxFieldChars:    lane.DefaultMaxFieldChars,
	})
	if err != nil || parsed.LaneID != singleLane {
		return failTail(reasonParseFailed)
	}

	findings := make([]lane.MergedFinding, 0, len(parsed.Findings))
	for _, f := range parsed.Findings {
		findings = append(findings, lane.MergedFinding{Finding: f, ReportedBy: []string{singleLane}})
	}
	text := strings.TrimRightFunc(raw[:sepOffset], unicode.IsSpace)
	return text, FindingsResult{Findings: findings, Available: true}, ""
}

// isFindingsTail reports whether a trimmed tail is empty or opens with a bare
// or json code fence, i.e. looks like an attempted findings block.
func isFindingsTail(tail []string) bool {
	open := strings.TrimRight(tail[0], " \t")
	return open == "" || open == codeFence || open == codeFence+"json"
}

// fencedBody returns the lines between an opening json fence and a closing
// fence, joined, or false when the tail is not exactly one such block.
func fencedBody(tail []string) (string, bool) {
	if len(tail) < 2 {
		return "", false
	}
	open := strings.TrimRight(tail[0], " \t")
	if open != codeFence && open != codeFence+"json" {
		return "", false
	}
	if tail[len(tail)-1] != codeFence {
		return "", false
	}
	inner := tail[1 : len(tail)-1]
	for _, line := range inner {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(trimmed, codeFence) || strings.HasPrefix(trimmed, tildeFence) {
			return "", false
		}
	}
	return strings.Join(inner, "\n"), true
}
