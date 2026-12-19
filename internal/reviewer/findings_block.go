package reviewer

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

const (
	// maxFindingsBlockLineBytes bounds the findings block line on its own.
	maxFindingsBlockLineBytes = 262144
	// maxNoteBodyBytes bounds the whole note body with the block appended; it
	// sits below GitLab's default 1048576-byte note limit.
	maxNoteBodyBytes = 900000

	findingsBlockOpen  = "<!-- mrinspect:findings v=1 "
	findingsBlockClose = " -->"

	omitLineTooLong = "line_too_long"
	omitBodyTooLong = "body_too_long"
	omitOpenFence   = "open_fence"
)

// blockFinding is the allowlisted serialization of one finding: nothing outside
// these fields can reach the block.
type blockFinding struct {
	Title      string   `json:"title"`
	Severity   string   `json:"severity"`
	Rationale  string   `json:"rationale"`
	File       string   `json:"file,omitempty"`
	Line       *int     `json:"line,omitempty"`
	EndLine    *int     `json:"endLine,omitempty"`
	Category   string   `json:"category,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
	ReportedBy []string `json:"reportedBy"`
}

type blockPayload struct {
	Partial  bool           `json:"partial"`
	Findings []blockFinding `json:"findings"`
}

// encodeFindingsBlock renders res as one HTML-comment line holding base64 JSON.
func encodeFindingsBlock(res FindingsResult) string {
	payload := blockPayload{Partial: res.Partial, Findings: make([]blockFinding, 0, len(res.Findings))}
	for _, f := range res.Findings {
		payload.Findings = append(payload.Findings, blockFinding{
			Title:      f.Title,
			Severity:   string(f.Severity),
			Rationale:  f.Rationale,
			File:       f.File,
			Line:       f.Line,
			EndLine:    f.EndLine,
			Category:   f.Category,
			Suggestion: f.Suggestion,
			ReportedBy: f.ReportedBy,
		})
	}
	// Marshal cannot fail: the payload holds only strings, bools, ints and slices.
	raw, _ := json.Marshal(payload)
	return findingsBlockOpen + base64.StdEncoding.EncodeToString(raw) + findingsBlockClose
}

// appendFindingsBlock adds the findings block as the last line of body. It is
// pure: when the block is left out, omitReason says why (empty when findings
// are simply unavailable) and the caller logs it.
func appendFindingsBlock(body string, res FindingsResult) (out string, omitReason string, blockBytes, bodyBytes int) {
	if !res.Available {
		return body, "", 0, len(body)
	}
	block := encodeFindingsBlock(res)
	switch {
	case len(block) > maxFindingsBlockLineBytes:
		omitReason = omitLineTooLong
	case len(body)+1+len(block) > maxNoteBodyBytes:
		omitReason = omitBodyTooLong
	case openFence(body):
		omitReason = omitOpenFence
	}
	if omitReason != "" {
		return body, omitReason, len(block), len(body)
	}
	return body + "\n" + block, "", len(block), len(body)
}

// openFence reports an odd number of lines opening with three backticks, i.e.
// a block appended after body would land inside an unclosed code fence.
func openFence(body string) bool {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), codeFence) {
			n++
		}
	}
	return n%2 == 1
}
