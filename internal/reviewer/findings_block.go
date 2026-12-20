package reviewer

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

const (
	// FindingsBlockLineLimit is the byte limit of the findings block line on its own.
	FindingsBlockLineLimit = 262144
	// maxNoteBodyBytes bounds the whole note body with the block appended; it
	// sits below GitLab's default 1048576-byte note limit.
	maxNoteBodyBytes = 900000

	// FindingsBlockOpen and FindingsBlockClose wrap the base64 payload on the
	// block line.
	FindingsBlockOpen  = "<!-- mrinspect:findings v=1 "
	FindingsBlockClose = " -->"

	omitLineTooLong = "line_too_long"
	omitBodyTooLong = "body_too_long"
	omitOpenFence   = "open_fence"
)

// BlockFinding is the allowlisted serialization of one finding: nothing outside
// these fields can reach the block.
type BlockFinding struct {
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

// BlockPayload is the JSON document carried (base64-encoded) by a findings block.
type BlockPayload struct {
	Partial  bool           `json:"partial"`
	Findings []BlockFinding `json:"findings"`
}

// BlockFindings converts res.Findings to their allowlisted block form. The
// result is never nil.
func BlockFindings(res FindingsResult) []BlockFinding {
	out := make([]BlockFinding, 0, len(res.Findings))
	for _, f := range res.Findings {
		out = append(out, BlockFinding{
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
	return out
}

// EncodeFindingsBlock renders res as one HTML-comment line holding base64 JSON.
func EncodeFindingsBlock(res FindingsResult) string {
	payload := BlockPayload{Partial: res.Partial, Findings: BlockFindings(res)}
	// Marshal cannot fail: the payload holds only strings, bools, ints and slices.
	raw, _ := json.Marshal(payload)
	return FindingsBlockOpen + base64.StdEncoding.EncodeToString(raw) + FindingsBlockClose
}

// appendFindingsBlock adds the findings block as the last line of body. It is
// pure: when the block is left out, omitReason says why (empty when findings
// are simply unavailable) and the caller logs it.
func appendFindingsBlock(body string, res FindingsResult) (out string, omitReason string, blockBytes, bodyBytes int) {
	if !res.Available {
		return body, "", 0, len(body)
	}
	block := EncodeFindingsBlock(res)
	switch {
	case len(block) > FindingsBlockLineLimit:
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
