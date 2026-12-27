package main

import (
	"fmt"
	"io"

	"mrinspect/internal/lane"
)

// parseStdin is the stdin of parse. Both fields are required.
type parseStdin struct {
	Lane  *string `json:"lane"`
	Reply *string `json:"reply"`
}

// parseStdout is the stdout of parse: findings when ok, otherwise reason.
type parseStdout struct {
	OK       bool            `json:"ok"`
	Findings *[]lane.Finding `json:"findings,omitempty"` // a pointer keeps an empty list
	Reason   string          `json:"reason,omitempty"`
}

// runParse turns the raw reply of one lane into findings. A reply the review
// would refuse is a result, not an error.
func runParse(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 0 {
		return errUsage
	}
	var in parseStdin
	if err := readInput(stdin, &in); err != nil {
		return err
	}
	if in.Lane == nil || in.Reply == nil {
		return fmt.Errorf(`%w: "lane" and "reply" are required`, errInput)
	}
	findings, err := parseReply(*in.Lane, *in.Reply)
	if err != nil {
		return writeOutput(stdout, parseStdout{Reason: err.Error()})
	}
	return writeOutput(stdout, parseStdout{OK: true, Findings: &findings})
}

// parseReply parses reply with the default limits and checks that it is the
// reply of the lane id, which the lane execution does and lane.Parse does not.
func parseReply(id, reply string) ([]lane.Finding, error) {
	parsed, err := lane.Parse(reply, lane.ParseLimits{
		MaxResponseBytes: lane.DefaultMaxResponseBytes,
		MaxFindings:      lane.DefaultMaxFindings,
		MaxJSONDepth:     lane.DefaultMaxJSONDepth,
		MaxFieldChars:    lane.DefaultMaxFieldChars,
	})
	if err != nil {
		return nil, err
	}
	if parsed.LaneID != id {
		return nil, fmt.Errorf("parse lane response: laneId mismatch: expected %q, got %q", id, parsed.LaneID)
	}
	return parsed.Findings, nil
}
