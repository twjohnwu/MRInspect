package mcpserver

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"mrinspect/internal/reviewer"
)

// Reasons decodeFindingsBlock reports (REQ-05, "findings 區塊的讀取").
const (
	reasonNoBlock            = "no_block"
	reasonTooLarge           = "too_large"
	reasonUnsupportedVersion = "unsupported_version"
	reasonBadBase64          = "bad_base64"
	reasonInvalidJSON        = "invalid_json"
)

// blockVersionPrefix is the part of reviewer.FindingsBlockOpen before the
// version digits; the version is read here so that any number is accepted as
// a block line and only then judged.
const blockVersionPrefix = "<!-- mrinspect:findings v="

// supportedBlockVersion is the only block version this reader understands.
const supportedBlockVersion = "1"

// decodeFindingsBlock reads the findings block of a review note body (REQ-05).
// It is the inverse of reviewer.EncodeFindingsBlock and runs the five steps in
// order; the first one that fails decides reason. reason is empty on success.
func decodeFindingsBlock(body string) (reviewer.BlockPayload, string) {
	// Step 1: the last non-blank line, without its trailing \r, must be a block line.
	line := lastNonBlankLine(body)
	version, content, ok := splitBlockLine(line)
	if !ok {
		return reviewer.BlockPayload{}, reasonNoBlock
	}
	// Step 2: size limit, checked before anything is decoded.
	if len(line) > reviewer.FindingsBlockLineLimit {
		return reviewer.BlockPayload{}, reasonTooLarge
	}
	// Step 3: version.
	if version != supportedBlockVersion {
		return reviewer.BlockPayload{}, reasonUnsupportedVersion
	}
	// Step 4: base64.
	raw, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return reviewer.BlockPayload{}, reasonBadBase64
	}
	// Step 5: JSON and its minimum structure.
	payload, ok := parseBlockPayload(raw)
	if !ok {
		return reviewer.BlockPayload{}, reasonInvalidJSON
	}
	return payload, ""
}

// lastNonBlankLine splits body into lines, drops the trailing \r of each, drops
// trailing blank lines and returns the last line left ("" for an empty body).
func lastNonBlankLine(body string) string {
	lines := strings.Split(body, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSuffix(lines[i], "\r")
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// splitBlockLine splits "<!-- mrinspect:findings v=<digits> <content> -->" into
// the version digits and the content. ok is false for any other line.
func splitBlockLine(line string) (version, content string, ok bool) {
	if len(line) < len(blockVersionPrefix)+len(reviewer.FindingsBlockClose) ||
		!strings.HasPrefix(line, blockVersionPrefix) || !strings.HasSuffix(line, reviewer.FindingsBlockClose) {
		return "", "", false
	}
	inner := line[len(blockVersionPrefix) : len(line)-len(reviewer.FindingsBlockClose)]
	version, content, found := strings.Cut(inner, " ")
	if !found || version == "" {
		return "", "", false
	}
	for i := 0; i < len(version); i++ {
		if version[i] < '0' || version[i] > '9' {
			return "", "", false
		}
	}
	return version, content, true
}

// blockProbe checks the minimum structure of a payload: a findings array whose
// elements carry a string title and a string severity (pointers tell a missing
// or null key from an empty string).
type blockProbe struct {
	Findings []struct {
		Title    *string `json:"title"`
		Severity *string `json:"severity"`
	} `json:"findings"`
}

// parseBlockPayload decodes raw as a block payload. ok is false when it is not
// a JSON object, has no findings array, or a finding lacks a non-empty title
// or a severity string.
func parseBlockPayload(raw []byte) (reviewer.BlockPayload, bool) {
	var probe blockProbe
	if err := json.Unmarshal(raw, &probe); err != nil || probe.Findings == nil {
		return reviewer.BlockPayload{}, false
	}
	for _, f := range probe.Findings {
		if f.Title == nil || *f.Title == "" || f.Severity == nil {
			return reviewer.BlockPayload{}, false
		}
	}
	var payload reviewer.BlockPayload
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Findings == nil {
		return reviewer.BlockPayload{}, false
	}
	return payload, true
}
